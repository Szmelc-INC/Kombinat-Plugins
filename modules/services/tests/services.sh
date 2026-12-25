#!/usr/bin/env bash
# Tests of services, through the core and by hand, with stand-ins for systemctl, systemd-run, journalctl,
# loginctl and stat. Nothing reaches the user's own systemd or unit files.
# Run by the repository's check with KOMBINAT_BIN set to the built core.
set -euo pipefail
here=$(cd "$(dirname "$0")/.." && pwd)
bin=${KOMBINAT_BIN:?KOMBINAT_BIN must point at the built kombinat binary}
root=$(mktemp -d)
pids=()
cleanup() {
  for p in "${pids[@]}"; do kill "$p" 2>/dev/null || true; done
  rm -rf "${root:?}"
}
trap cleanup EXIT
fail() { printf '✗ services: %s\n' "$*" >&2; exit 1; }
unset KOMBINAT_ACTOR KOMBINAT_CONFIG KOMBINAT_DATA KOMBINAT_EVENTS XDG_CONFIG_HOME XDG_RUNTIME_DIR DBUS_SESSION_BUS_ADDRESS
export KOMBINAT_ROOT=$root HOME=$root/home NO_COLOR=1
units=$HOME/.config/systemd/user
s=$root/state # one file per fact the stand-ins know
mkdir -p "$root"/{modules,config,bin,fake,var/run} "$HOME" "$s" "$units"
cp -R "$here" "$root/modules/services"

cat >"$root/fake/systemctl" <<SH
#!/bin/sh
printf '%s\n' "\$*" >>"$root/calls"
[ "\$1" = --user ] || exit 9
shift
[ ! -e "$s/fail-\$1" ] || exit 1
case \$* in
  "show --property=UnitPath --value") [ -e "$s/dead" ] && exit 1; echo "/x/user.control $units /etc/systemd/user" ;;
  *--property=ActiveState*) if [ -e "$s/active-\$2" ]; then echo active; else echo inactive; fi ;;
  *--property=SubState*) echo dead ;;
  *--property=UnitFileState*) if [ -e "$s/enabled-\$2" ]; then echo enabled; fi ;;
  *--property=MainPID*) echo 0 ;;
  *--property=FragmentPath*) cat "$s/fragment-\$2" 2>/dev/null ;;
  enable*) shift; for u; do touch "$s/enabled-\$u"; done ;;
  disable*) shift; for u; do rm -f "$s/enabled-\$u"; done ;;
  start*) shift; for u; do touch "$s/active-\$u"; done ;;
esac
exit 0
SH
cat >"$root/fake/systemd-run" <<SH
#!/bin/sh
printf 'systemd-run %s\n' "\$*" >>"$root/calls"
[ ! -e "$s/fail-run" ]
SH
cat >"$root/fake/journalctl" <<SH
#!/bin/sh
printf 'journalctl %s\n' "\$*" >>"$root/calls"
printf 'serving token=abcdefgh12345 \033[31mok\n'
SH
cat >"$root/fake/loginctl" <<SH
#!/bin/sh
printf 'loginctl %s\n' "\$*" >>"$root/calls"
cat "$s/linger" 2>/dev/null || echo no
SH
cat >"$root/fake/stat" <<SH
#!/bin/sh
cat "$s/fs" 2>/dev/null || echo ext2/ext3
SH
chmod +x "$root/fake/"*
export PATH=$root/fake:$PATH
[[ $(command -v systemctl) == "$root/fake/systemctl" ]] || fail "the stand-ins must come first"

run() { "$bin" module run services -- "$@"; }
# expect CODE CMD...: run it, keep stdout in $out and stderr in $err, and compare the exit code.
expect() {
  local want=$1 rc=0
  shift
  out=$("$@" 2>"$root/err") || rc=$?
  err=$(cat "$root/err")
  [[ $rc == "$want" ]] || fail "$* exited $rc, want $want; stdout: $out; stderr: $err"
}
has() { [[ $1 == *"$2"* ]] || fail "want \"$2\" in: $1"; }
called() { grep -qF -- "$1" "$root/calls" || fail "no call \"$1\" in: $(cat "$root/calls")"; }
# No run may stop or restart anything itself: that would end the core it runs in.
gentle() { if grep -E '^--user (stop|restart|try-restart|kill)' "$root/calls"; then fail "a direct stop"; fi; }
quiet() { if grep -E '^--user (daemon-reload|enable|disable|start|stop)|^systemd-run' "$root/calls"; then fail "$1 must change nothing"; fi; }
fresh() { : >"$root/calls"; }
fresh

"$bin" module check >/dev/null 2>&1 || fail "$("$bin" module check 2>&1)"
"$bin" module enable services >/dev/null 2>&1
diff <(jq -r 'keys[]' "$here/locales/en.json") <(jq -r 'keys[]' "$here/locales/pl.json") >/dev/null || fail "language packs differ"
expect 0 run help
expect 2 run nope
expect 2 run install now
expect 0 run --json status
[[ $(jq -r .data.directory <<<"$out") == "$units" ]] || fail "the unit directory must lie in the test's home: $out"
[[ $(jq -c '[.data.units[].file]' <<<"$out") == '["missing","missing"]' && $(jq .data.lingering <<<"$out") == false ]] || fail "empty: $out"
has "$out" "enable-linger"

# ---- refusals before anything exists -------------------------------------------------------
expect 4 run install
has "$err" "build the core first"
printf '#!/bin/sh\n' >"$root/bin/kombinat"
chmod +x "$root/bin/kombinat"
echo v9fs >"$s/fs"
expect 4 run install
has "$err" "Windows disk"
rm "$s/fs"
touch "$s/dead"
expect 6 run install
expect 6 run status
rm "$s/dead"
printf '[units]\ndir = "/elsewhere"\n' >"$root/config/services.toml"
expect 6 run install
has "$err" "does not read /elsewhere"
printf '[units]\npath = "bin:/usr/bin"\n' >"$root/config/services.toml"
expect 5 run install
rm "$root/config/services.toml"
expect 3 run uninstall
expect 3 run restart
for verb in install restart uninstall; do
  expect 7 env KOMBINAT_ACTOR=module:other sh "$root/modules/services/src/cli.sh" "$verb"
done
[[ -z $(ls -A "$units") ]] || fail "a refusal wrote a file"
quiet "a refusal"

# ---- a unit someone else wrote ---------------------------------------------------------------
printf '[Service]\nExecStart=/opt/other\nEnvironment=KEY=private-value\n' >"$units/kombinat.service"
before=$(sha256sum "$units/kombinat.service")
touch "$s/active-kombinat.service"
expect 4 run install
has "$out" "-ExecStart=/opt/other"
has "$out" "+ExecStart=$root/bin/kombinat serve"
has "$err" "kombinat.service (foreign)"
[[ $err != *private-value* ]] || fail "a private value on stderr reaches the log"
[[ $(sha256sum "$units/kombinat.service") == "$before" && $(ls -A "$units") == kombinat.service ]] || fail "a foreign unit was touched"
expect 3 run uninstall
[[ $(sha256sum "$units/kombinat.service") == "$before" ]] || fail "uninstall touched a foreign unit"
quiet "a foreign unit"
if "$bin" --json log --tail 50 | grep -q private-value; then fail "a private value in the log"; fi
mv "$units/kombinat.service" "$root/kept"
ln -s "$root/kept" "$units/kombinat.service"
expect 4 run install
[[ -L $units/kombinat.service ]] || fail "a link was replaced"
rm "$units/kombinat.service"
echo /etc/systemd/user/kombinat.service >"$s/fragment-kombinat.service"
expect 4 run install
has "$out" "comes from /etc/systemd/user/kombinat.service"
echo "$units/kombinat.service" >"$s/fragment-kombinat.service"

# ---- install over a running service, which goes on running -----------------------------------
fresh
expect 0 run install
has "$out" "runs with its old settings until"
has "$out" "No bin/interfaces-web"
called "--user enable kombinat.service"
gentle
if grep -q -- '--user start' "$root/calls"; then fail "an active unit was started"; fi
grep -qx "ExecStart=$root/bin/kombinat serve" "$units/kombinat.service" || fail "$(cat "$units/kombinat.service")"
grep -q "^Environment=PATH=$root/fake:" "$units/kombinat.service" || fail "PATH: $(cat "$units/kombinat.service")"
if grep -q '^Environment=PATH=.*/mnt/[a-z]/' "$units/kombinat.service"; then fail "Windows directories in PATH"; fi
[[ $("$bin" --json log --action services --tail 1 | jq -r '.[0].action') == services.install ]] || fail "event"
rm "$s/active-kombinat.service"

# ---- the web unit joins, both start; a second install changes nothing ------------------------
cp "$root/bin/kombinat" "$root/bin/interfaces-web"
core_unit=$(sha256sum "$units/kombinat.service")
fresh
expect 0 env PATH="$PATH:/usr/sbin" "$bin" module run services -- install
called "--user start kombinat.service kombinat-web.service"
gentle
[[ $(sha256sum "$units/kombinat.service") == "$core_unit" ]] || fail "the PATH of the first install must stay"
fresh
echo yes >"$s/linger"
expect 0 run install
has "$out" "Already installed"
[[ $out != *enable-linger* ]] || fail "lingering is on: $out"
if grep -E -- '--user (daemon-reload|start)' "$root/calls"; then fail "a second install must change nothing"; fi
expect 0 run --json status
[[ $(jq -c '[.data.units[] | [.file, .active, .enabled]]' <<<"$out") == '[["ours","active",true],["ours","active",true]]' ]] || fail "status: $out"
expect 0 run status
has "$out" "kombinat-web.service: file ours, active"

# ---- journal ---------------------------------------------------------------------------------
fresh
expect 0 run logs web --lines 5
has "$out" "token=*** "
[[ $out != *$'\033'* ]] || fail "control characters in the journal"
called "--lines=5 --unit=kombinat-web.service"
expect 2 run logs sshd
for n in 0 5000 x 99999; do expect 2 run logs --lines "$n"; done

# ---- restart is handed over ------------------------------------------------------------------
fresh
expect 0 run restart web
called "--on-active=1s --timer-property=AccuracySec=100ms -- sh -c systemctl --user try-restart kombinat-web.service"
expect 0 run restart
called "try-restart kombinat.service kombinat-web.service"
gentle
touch "$s/fail-run"
expect 6 run restart
has "$err" "systemctl --user restart kombinat.service kombinat-web.service"
rm "$s/fail-run"

# ---- another root, a change by hand ----------------------------------------------------------
mkdir -p "$root/second/bin"
cp "$root/bin/kombinat" "$root/second/bin/"
expect 4 env KOMBINAT_CFG_ROOT_DIR="$root/second" sh "$root/modules/services/src/cli.sh" install
has "$out" "belongs to another Kombinat root"
expect 3 env KOMBINAT_CFG_ROOT_DIR="$root/second" sh "$root/modules/services/src/cli.sh" uninstall
echo 'Nice=5' >>"$units/kombinat-web.service"
expect 4 run install
has "$out" "was changed by hand"
has "$out" "-Nice=5"

# ---- uninstall: files now, the stop handed over, a copy of the changed file --------------------
fresh
expect 0 run uninstall
gentle
called "--user disable kombinat-web.service kombinat.service"
called "sh -c systemctl --user stop kombinat-web.service kombinat.service; systemctl --user daemon-reload"
[[ -z $(ls -A "$units") ]] || fail "uninstall left: $(ls -A "$units")"
grep -q Nice=5 "$root/var/modules/services/kombinat-web.service.edited" || fail "no copy of the changed unit"
[[ -z $(find "$s" -name 'enabled-*') ]] || fail "still enabled"
rm -f "$s"/active-*

# ---- systemd refuses the new units: everything as before ---------------------------------------
for verb in daemon-reload enable; do
  touch "$s/fail-$verb"
  expect 6 run install
  has "$err" "as they were"
  [[ -z $(ls -A "$units") ]] || fail "$verb: a failed install left $(ls -A "$units")"
  rm "$s/fail-$verb"
done

# ---- a core started by hand serves this root: installed, not started ----------------------------
mkdir -p "$root/hand"
# A shell under that name that waits for ever; a renamed sleep does not run where one program holds all of coreutils.
cp "$BASH" "$root/hand/kombinat"
mkfifo "$root/hand/wait"
# shellcheck disable=SC2016 # $0 is for the inner shell.
"$root/hand/kombinat" -c 'read -r _ <>"$0"' "$root/hand/wait" &
pids+=("$!")
printf '{"pid": %s}\n' "$!" >"$root/var/run/api.json"
for _ in $(seq 50); do [[ $(cat "/proc/$!/comm") == kombinat ]] && break; sleep 0.1; done
fresh
expect 0 run install
has "$out" "started by hand"
if grep -q -- '--user start' "$root/calls"; then fail "a second core was started"; fi
expect 0 run --json status
[[ $(jq '.data.units[0].by_hand' <<<"$out") == "$!" ]] || fail "by hand: $out"

[[ $("$bin" --json log --action services --tail 20 | jq -r '[.[].action] | join(" ")') == "services.install services.install services.restart services.restart services.uninstall services.install" ]] || fail "events"
printf '✓ services: refusals, install, journal, restart, uninstall and rollback passed\n'
