#!/usr/bin/env bash
# Backup tests: a made-up installation, copied, damaged and put back; retention, leftovers and the
# worker. Run by the repository's check with KOMBINAT_BIN set to the built core.
# shellcheck disable=SC2016 # the variables are PHP's own
set -euo pipefail
here=$(cd "$(dirname "$0")/.." && pwd)
bin=${KOMBINAT_BIN:?KOMBINAT_BIN must point at the built kombinat binary}
tmp=$(mktemp -d)
root=$tmp/kombinat
out_dir=$tmp/drive/copies
pids=()
# shellcheck disable=SC2329 # called by the trap
cleanup() {
  for p in "${pids[@]}"; do kill "$p" 2>/dev/null || true; done
  wait 2>/dev/null || true
  chmod -R u+rwX "$tmp" 2>/dev/null || true
  rm -rf "$tmp"
}
trap cleanup EXIT
export KOMBINAT_ROOT=$root NO_COLOR=1
unset KOMBINAT_ACTOR KOMBINAT_CONFIG KOMBINAT_EVENTS KOMBINAT_BUS
fail() { printf '✗ backup: %s\n' "$*" >&2; exit 1; }
expect() {
  local want=$1 rc=0
  shift
  out=$("$@" 2>"$tmp/.stderr") || rc=$?
  err=$(cat "$tmp/.stderr")
  [[ $rc == "$want" ]] || fail "$* exited $rc, want $want; stdout: $out; stderr: $err"
}
is() { [[ $(jq -r "$1" <<<"$out") == "$2" ]] || fail "$1 is $(jq -r "$1" <<<"$out"), want $2: $out"; }
wait_for() { for _ in {1..100}; do "$@" && return 0; sleep 0.2; done; return 1; }
sql() { php -r '$d = new PDO("sqlite:" . $argv[1]); $d->setAttribute(PDO::ATTR_ERRMODE, PDO::ERRMODE_EXCEPTION); foreach ($d->query($argv[2]) ?: [] as $r) { echo $r[0], "\n"; }' "$1" "$2"; }

# ---- texts ---------------------------------------------------------------------------------
keys() { jq -r 'keys[]' "$here/locales/$1.json"; }
diff <(keys en) <(keys pl) >/dev/null || fail "en.json and pl.json hold different keys"
want=$(grep -oE "'ui\.[a-z.]*[a-z]'" "$here/ui/page.js" | tr -d "'" | sort -u; grep -oE "KINDS = \[.*\]" "$here/ui/page.js" | grep -oE "'[a-z]+'" | tr -d "'" | sed 's/^/fail./')
while read -r k; do keys pl | grep -qxF "module.backup.$k" || fail "no text for $k"; done <<<"$want"
while read -r k; do grep -qxF "${k#module.backup.}" <<<"$want" || fail "nothing uses $k"; done < <(keys en | grep -E '\.(ui|fail)\.')
if grep -nE 'innerHTML|outerHTML|insertAdjacentHTML|document\.write' "$here/ui/page.js"; then fail "the page writes HTML"; fi

# ---- a made-up installation ------------------------------------------------------------------
data=$root/var/modules/backup
mkdir -p "$data" "$root/config" "$root/secrets" "$root/modules" "$tmp/drive" "$root"/var/modules/{notes/deep,coop,interfaces-web/sessions,workshop/repo.git,odd}
printf 'the-api-token\n' >"$root/secrets/token-api"
printf '[output]\nlocale = "pl"\n' >"$root/config/notes.local.toml"
printf 'x = 1\n' >"$root/config/notes.toml"
printf 'private words\n' >"$root/var/modules/notes/deep/a b.txt"
printf 'key\n' >"$root/var/modules/coop/identity.json"
printf 'login\n' >"$root/var/modules/interfaces-web/sessions/abc"
printf 'tok\n' >"$root/var/modules/odd/discord-token.txt"
printf 'pack\n' >"$root/var/modules/workshop/repo.git/pack"
printf '[]\n' >"$root/var/modules/workshop/installed.json"
ln -s "$root/secrets/token-api" "$root/var/modules/odd/link"
head -c 2000000 /dev/zero >"$root/var/modules/odd/big.bin"
php -r '$s = stream_socket_server("unix://" . $argv[1]); sleep(120);' "$root/var/modules/odd/live.sock" &
pids+=("$!")
db=$root/var/modules/notes/notes.sqlite
sql "$db" 'PRAGMA journal_mode = WAL' >/dev/null
sql "$db" 'CREATE TABLE notes (id INTEGER PRIMARY KEY, text TEXT)'
sql "$db" "INSERT INTO notes (text) VALUES ('first'), ('second')"
# a program that has the database open, with a change that is only in its WAL and one that is not finished
php -r '$d = new PDO("sqlite:" . $argv[1]); $d->exec("PRAGMA wal_autocheckpoint = 0"); $d->exec("INSERT INTO notes (text) VALUES (\"in the wal\")"); $d->exec("BEGIN IMMEDIATE"); $d->exec("INSERT INTO notes (text) VALUES (\"unfinished\")"); touch($argv[2]); sleep(120);' "$db" "$tmp/open" &
writer=$!
pids+=("$writer")
wait_for test -e "$tmp/open" || fail "the writer never opened the database"
wait_for test -S "$root/var/modules/odd/live.sock" || fail "no socket"

cfg=$(jq -nc --arg d "$out_dir" '{target:{dir:$d},keep:{copies:2},limits:{file_mb:1}}')
bk() { (cd "$here" && env KOMBINAT_DATA="$data" KOMBINAT_CONFIG="$cfg" "${extra[@]}" php -f src/cli.php -- "$@"); }
extra=(KOMBINAT_EVENTS="$tmp/events")

# ---- what is refused -----------------------------------------------------------------------------
expect 0 bk help
expect 2 bk nope
expect 3 bk check
expect 5 env KOMBINAT_CONFIG='{"keep":{"copies":0}}' KOMBINAT_DATA="$data" php -f "$here/src/cli.php" -- status
expect 5 env KOMBINAT_CONFIG='{"target":{"dir":"/a/../b"}}' KOMBINAT_DATA="$data" php -f "$here/src/cli.php" -- status
expect 7 env KOMBINAT_ACTOR=module:other KOMBINAT_CONFIG="$cfg" KOMBINAT_DATA="$data" php -f "$here/src/cli.php" -- now
[[ ! -e $out_dir ]] || fail "a refused copy made its folder"
expect 10 env KOMBINAT_CONFIG='{"target":{"dir":"/no/such/drive"}}' KOMBINAT_DATA="$data" php -f "$here/src/cli.php" -- now
expect 10 env KOMBINAT_CONFIG="{\"target\":{\"dir\":\"$root/config/x\"}}" KOMBINAT_DATA="$data" php -f "$here/src/cli.php" -- now
expect 0 bk --json status
is '.data.failed.code' target
is '.data.last' null

# ---- a copy ----------------------------------------------------------------------------------------
expect 0 bk --json now
first=$(jq -r .data.copy.name <<<"$out")
copy=$out_dir/$first
[[ $(cd "$copy/files" && find . -type f | sort | tr '\n' ' ') == './config/notes.local.toml ./var/modules/notes/deep/a b.txt ./var/modules/notes/notes.sqlite ./var/modules/workshop/installed.json ' ]] ||
  fail "the copy holds: $(cd "$copy/files" && find . -type f | sort)"
if grep -rqE 'the-api-token|^key$|^login$|^tok$' "$copy"; then fail "a secret is in the copy"; fi
jq -e '[.skipped[] | .path + " " + .why] | sort == ["var/modules/coop/identity.json secret", "var/modules/interfaces-web/sessions secret", "var/modules/odd/big.bin large", "var/modules/odd/discord-token.txt secret", "var/modules/odd/link link", "var/modules/odd/live.sock special", "var/modules/workshop/repo.git excluded"]' "$copy/manifest.json" >/dev/null || fail "skipped: $(jq -c .skipped "$copy/manifest.json")"
[[ $(sql "$copy/files/var/modules/notes/notes.sqlite" 'SELECT group_concat(text) FROM notes') == 'first,second,in the wal' ]] || fail "the copied database is not consistent"
(cd "$copy" && sha256sum --quiet -c SHA256SUMS) || fail "sha256sum does not accept the list"
[[ $(find "$out_dir" -perm /077 | wc -l) == 0 ]] || fail "others may read the copy"
expect 0 bk --json status
is '.data.last.name' "$first"
is '.data.failed' null
is '.data.target.inside' false
jq -se 'length == 1 and .[0].action == "backup.made" and .[0].payload.files == 4' "$tmp/events" >/dev/null || fail "events: $(cat "$tmp/events")"
if grep -qE 'a b.txt|private words|notes.sqlite|drive' "$tmp/events"; then fail "an event tells what is in the copy"; fi

# ---- damage, and putting it back the way MODULE.md says ------------------------------------------------
kill "$writer"
wait "$writer" 2>/dev/null || true
expect 0 bk check "$first"
broken=$tmp/broken
cp -R "$copy" "$broken"
printf 'X' | dd of="$copy/files/var/modules/notes/notes.sqlite" bs=1 seek=5000 conv=notrunc 2>/dev/null
expect 14 bk check "$first"
[[ $out == *notes.sqlite* ]] || fail "check does not name the damaged file: $out"
if (cd "$copy" && sha256sum --quiet -c SHA256SUMS >/dev/null 2>&1); then fail "sha256sum misses the damage"; fi
rm -r "$copy"
mv "$broken" "$copy"
expect 0 bk check
head -c 9000 /dev/urandom >"$db" # the live database is destroyed
rm "$root/config/notes.local.toml"
: >"$tmp/events"
expect 12 bk now
jq -se 'length == 1 and .[0].action == "backup.failed" and .[0].payload.code == "database"' "$tmp/events" >/dev/null || fail "no event of the failure: $(cat "$tmp/events")"
[[ $(find "$out_dir" -mindepth 1 -maxdepth 1 -name 'kombinat-backup-*' | wc -l) == 1 ]] || fail "a failed copy looks like a good one"
expect 0 bk --json status
is '.data.failed.code' database
is '.data.last.name' "$first"
rm -f "$db" "$db-wal" "$db-shm"
cp -R "$copy/files/." "$root/"
[[ $(sql "$db" 'SELECT count(*) FROM notes') == 3 && $(sql "$db" 'PRAGMA integrity_check') == ok ]] || fail "the restored database is not whole"
[[ $(cat "$root/config/notes.local.toml") == *'locale = "pl"'* ]] || fail "the settings are not back"

# ---- leftovers, retention, and what is not ours -------------------------------------------------------------
# an interrupted run of this installation, one of another, an unmarked folder, and look-alikes
mkdir -p "$out_dir/.kombinat-backup-20260101T000000Z.partial/files" "$out_dir/.kombinat-backup-20260102T000000Z.partial" "$out_dir/kombinat-backup-20250101T000000Z" "$out_dir/kombinat-backup-old" "$out_dir/Photos"
cp "$copy/backup.json" "$out_dir/.kombinat-backup-20260101T000000Z.partial/"
printf 'half' >"$out_dir/.kombinat-backup-20260101T000000Z.partial/files/x"
printf '{"format":"kombinat-backup","version":1,"install":"0000000000000000"}' | tee "$out_dir/.kombinat-backup-20260102T000000Z.partial/backup.json" >"$out_dir/kombinat-backup-20250101T000000Z/backup.json"
cp "$copy/manifest.json" "$out_dir/kombinat-backup-20250101T000000Z/"
printf 'mine\n' | tee "$out_dir/Photos/a.jpg" >"$out_dir/kombinat-backup-old/mine"
older() { cp -R "$copy" "$out_dir/$1"; }
older kombinat-backup-20260301T000000Z
older kombinat-backup-20260302T000000Z
printf 'my note\n' >"$out_dir/kombinat-backup-20260302T000000Z/note.txt" # somebody put a file into it
sleep 1
expect 0 bk --json now
second=$(jq -r .data.copy.name <<<"$out")
is .data.copy.removed 1
[[ $(find "$out_dir" -mindepth 1 -maxdepth 1 -printf '%f\n' | sort | tr '\n' ' ') == "$(printf '%s\n' .kombinat-backup-20260102T000000Z.partial Photos kombinat-backup-20250101T000000Z kombinat-backup-20260302T000000Z kombinat-backup-old "$first" "$second" | sort | tr '\n' ' ')" ]] ||
  fail "after the retention: $(ls -A "$out_dir")"

# ---- when: a missed day is made up for, a failure waits, local time ---------------------------------------------
due() { (cd "$here" && env TZ=Europe/Warsaw KOMBINAT_DATA="$data" KOMBINAT_CONFIG="$cfg" php -r 'require "src/backup.php"; echo Kombinat\Backup\due(Kombinat\Backup\config(), strtotime($argv[1])) ? "yes" : "no";' "$1"); }
today=$(date -u +%F)
printf '{"failed":{"at":"%s"}}' "$(date -u +%FT%TZ)" >"$data/state.json"
[[ $(due "$today 23:59:59 UTC + 2 days") == yes && $(due "now + 10 minutes") == no ]] || fail "a failure must wait, not stop the copies"
rm "$data/state.json"
[[ $(due "$today 23:59:59 UTC + 2 days") == yes ]] || fail "a missed day is not made up for"
planned() { (cd "$here" && env TZ=Europe/Warsaw KOMBINAT_DATA="$data" php -r 'require "src/backup.php"; echo gmdate("Y-m-d H:i", Kombinat\Backup\planned(Kombinat\Backup\config(), strtotime($argv[1])));' "$1"); }
[[ $(planned '2026-07-10 11:00 UTC') == '2026-07-10 10:00' ]] || fail "summer noon: $(planned '2026-07-10 11:00 UTC')"
[[ $(planned '2026-12-10 10:59 UTC') == '2026-12-09 11:00' ]] || fail "before noon the plan is yesterday's: $(planned '2026-12-10 10:59 UTC')"

# ---- mesh: defaults, the worker, a request, output kept out of the log ---------------------------------------------------
kill "${pids[0]}" 2>/dev/null || true
rm "$root/secrets/token-api" # the core makes its own
cp -R "$here" "$root/modules/backup"
diff <("$bin" --json config show backup | jq -S .) <(cd "$here" && env -u KOMBINAT_CONFIG php -f src/cli.php -- config | jq -S .) >/dev/null || fail "config.default.toml and src/backup.php disagree"
printf '[api]\nport = 0\n[modules]\ngrants = ["backup:worker"]\n' >"$root/config/core.toml"
printf '[target]\ndir = "%s"\n[keep]\ncopies = 30\n[limits]\nfile_mb = 1\n' "$out_dir" >"$root/config/backup.local.toml"
"$bin" module check >/dev/null 2>&1 || fail "module check: $("$bin" module check 2>&1)"
"$bin" module enable backup >/dev/null 2>&1
rm -r "${out_dir:?}/$first" "${out_dir:?}/$second" "${out_dir:?}/kombinat-backup-20260302T000000Z"
"$bin" serve >"$tmp/serve.log" 2>&1 &
pids+=("$!")
made() { "$bin" --json log --action backup.made --tail 5 | jq -e --arg w "$1" 'any(.[]; .payload.why == $w and .actor == "module:backup")' >/dev/null; }
wait_for made daily || fail "the worker made no copy: $("$bin" log --tail 20) $(cat "$tmp/serve.log")"
sleep 1
expect 0 "$bin" module run backup -- --json now
is .data.done true
made asked || fail "a request is not done by the worker"
expect 0 "$bin" module run backup -- --json status
is .data.daily.worker true
is .data.daily.old_settings false
name=$(jq -r .data.last.name <<<"$out")
[[ -f $out_dir/$name/files/var/kombinat.db ]] || fail "the core's own database is not in the copy"
[[ $(sql "$out_dir/$name/files/var/kombinat.db" "SELECT count(*) > 0 FROM events") == 1 ]] || fail "the copied event log is empty"
if "$bin" --json log --tail 50 | grep -q 'private words\|a b.txt'; then fail "the content of a copy reached the log"; fi
printf '✓ backup: copy, damage, restore, retention and worker tests passed\n'
