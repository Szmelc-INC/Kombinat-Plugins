#!/usr/bin/env bash
# Control module tests: standalone and inside the mesh, with stand-ins for systemd and a local
# repository whose "core" is a tiny Go program. Nothing reaches the network or the user's units.
# Run by `make modules-test` with KOMBINAT_BIN set to the built core.
set -euo pipefail
here=$(cd "$(dirname "$0")/.." && pwd)
bin=${KOMBINAT_BIN:?KOMBINAT_BIN must point at the built kombinat binary}
root=$(mktemp -d)
pids=()
cleanup() {
  for p in "${pids[@]}"; do kill -9 "$p" 2>/dev/null || true; done
  rm -rf "$root"
}
trap cleanup EXIT
export KOMBINAT_ROOT=$root NO_COLOR=1
unset KOMBINAT_DATA KOMBINAT_EVENTS KOMBINAT_CONFIG
export GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1
export GIT_AUTHOR_NAME=t GIT_AUTHOR_EMAIL=t@example.invalid GIT_COMMITTER_NAME=t GIT_COMMITTER_EMAIL=t@example.invalid

fail() { printf '✗ control: %s\n' "$*" >&2; exit 1; }
for tool in php go git jq; do
  if ! command -v "$tool" >/dev/null 2>&1; then
    [[ -z ${KOMBINAT_REQUIRE_RUNTIMES:-} ]] || fail "$tool is required (KOMBINAT_REQUIRE_RUNTIMES)"
    printf -- '- control: skipped, %s is missing\n' "$tool"
    exit 0
  fi
done

# expect CODE CMD...: run, keep stdout in $out and stderr in $err, check the exit code.
expect() {
  local want=$1 rc=0
  shift
  out=$("$@" 2>"$root/.stderr") || rc=$?
  err=$(cat "$root/.stderr")
  [[ $rc == "$want" ]] || fail "$* exited $rc, want $want; stdout: $out; stderr: $err"
}
has() { [[ $1 == *"$2"* ]] || fail "want \"$2\" in: $1"; }

for f in "$here"/src/*.php; do
  php -l "$f" >/dev/null || fail "php -l $f"
done

# ---- fixtures: a checkout with a remote, stand-ins for systemd --------------
remote=$root/remote.git work=$root/checkout fake=$root/fake
git init --quiet --bare --initial-branch=main "$remote"
mkdir -p "$work/core/cmd/kombinat" "$work/modules/app/src/ui" "$work/bin" "$work/secrets" "$fake"
printf 'module example.invalid/k\n\ngo 1.21\n' >"$work/go.mod"
printf 'module example.invalid/app\n\ngo 1.21\n' >"$work/modules/app/go.mod"
cat >"$work/core/cmd/kombinat/main.go" <<'EOF'
package main

import (
	"fmt"
	"os"
)

func main() {
	if len(os.Args) > 1 && os.Args[1] == "version" {
		fmt.Println("kombinat v1")
		return
	}
	if _, err := os.Stat(os.Getenv("KOMBINAT_ROOT") + "/modules/bad"); err == nil {
		fmt.Fprintln(os.Stderr, "bad module")
		os.Exit(1)
	}
}
EOF
printf 'package main\n\nfunc main() { println("app v1") }\n' >"$work/modules/app/src/ui/main.go"
printf '/bin/\n/var/\n/secrets/\n' >"$work/.gitignore"
git init --quiet --initial-branch=main "$work"
git -C "$work" remote add origin "$remote"
commit() { git -C "$work" add -A && git -C "$work" commit --quiet -m "$1" && git -C "$work" push --quiet origin HEAD:main; }
commit one
one=$(git -C "$work" rev-parse HEAD)
(cd "$work" && CGO_ENABLED=0 go build -buildvcs=false -o bin/kombinat ./core/cmd/kombinat)
(cd "$work/modules/app" && CGO_ENABLED=0 go build -buildvcs=false -o ../../bin/app ./src/ui)
# newer VERSION: a commit on the remote that the checkout does not have.
newer() { commit "$1" && git -C "$work" reset --quiet --hard "$one"; }

cat >"$fake/systemctl" <<EOF
#!/usr/bin/env bash
printf 'systemctl %s\n' "\$*" >>"$root/calls"
case "\$2" in
  show)
    printf 'Id=kombinat.service\nDescription=The core\nLoadState=loaded\nActiveState=active\nSubState=running\nUnitFileState=enabled\nActiveEnterTimestamp=@1700000000\nMainPID=4242\nNRestarts=3\nMemoryCurrent=1048576\n\n'
    printf 'Id=kombinat-web.service\nDescription=\nLoadState=not-found\nActiveState=inactive\nSubState=dead\nActiveEnterTimestamp=\nMainPID=0\nNRestarts=0\nMemoryCurrent=[not set]\n' ;;
  is-active) case "\$*" in *kombinat-update*) cat "$root/updating"; exit 3 ;; *kombinat-web*) exit 3 ;; esac ;;
  --version) echo 'systemd 999' ;;
esac
EOF
cat >"$fake/systemd-run" <<EOF
#!/usr/bin/env bash
printf 'systemd-run %s\n' "\$*" >>"$root/calls"
while [[ \$1 != -- ]]; do shift; done
shift
if [[ \$1 == bash ]]; then "\$@" || true; fi
EOF
cat >"$fake/journalctl" <<EOF
#!/usr/bin/env bash
printf 'journalctl %s\n' "\$*" >>"$root/calls"
printf 'started token=abcdefgh12345 ok\n'
EOF
chmod +x "$fake"/*
echo inactive >"$root/updating"
: >"$root/calls"

mkdir -p "$root/modules" "$root/config"
cp -R "$here" "$root/modules/control"
cat >"$root/config/control.toml" <<EOF
[root]
dir = "$work"
[tools]
systemctl = "$fake/systemctl"
systemd_run = "$fake/systemd-run"
journalctl = "$fake/journalctl"
find_session = false
EOF

# ---- defaults in code and config agree; standalone refuses without data -------
core_cfg=$(KOMBINAT_ROOT=$root/plain bash -c 'mkdir -p "$KOMBINAT_ROOT/modules" && cp -R "$1" "$KOMBINAT_ROOT/modules/control" && "$2" --json config show control' _ "$here" "$bin")
diff <(jq -S . <<<"$core_cfg") <(php -f "$here/src/cli.php" -- config | jq -S .) >/dev/null || fail "config.default.toml and src/control.php disagree"
expect 5 php -f "$here/src/cli.php" -- status
has "$err" KOMBINAT_DATA
expect 0 php -f "$here/src/cli.php" -- help
expect 2 php -f "$here/src/cli.php" -- nonsense
diff <(jq -r 'keys[]' "$here/locales/en.json") <(jq -r 'keys[]' "$here/locales/pl.json") >/dev/null || fail "language packs differ"

# ---- mesh -----------------------------------------------------------------------
"$bin" module check >/dev/null 2>&1 || fail "module check"
"$bin" module enable control >/dev/null 2>&1
run() { "$bin" module run control -- "$@"; }
j() { run --json "$@"; }
api() { printf '%s' "$1" | "$bin" module run --stdin --entrypoint api control; }
# logged ACTION: the newest module event is ACTION, counted by its run, nothing rejected.
logged() {
  local log
  log=$("$bin" --json log --tail 2)
  [[ $(jq -r '.[0].action' <<<"$log") == "$1" ]] || fail "want event $1: $log"
  [[ $(jq -r '.[1].payload.events' <<<"$log") == 1 ]] || fail "run must count one event: $log"
}

# services
expect 0 j status
[[ $(jq -c '[.data.units[] | [.name, .found, .active, .pid, .memory, .since, .restarts]]' <<<"$out") == '[["kombinat.service",true,"active",4242,1048576,"2023-11-14T22:13:20Z",3],["kombinat-web.service",false,"inactive",0,0,"",0]]' ]] || fail "units: $out"
expect 0 run restart kombinat.service
logged control.unit
has "$(tail -1 "$root/calls")" "--on-active=1s"
has "$(tail -1 "$root/calls")" "systemctl --user restart kombinat.service"
expect 0 run restart
has "$(tail -1 "$root/calls")" "restart kombinat.service kombinat-web.service"
expect 3 run restart sshd.service
expect 2 run stop --now
expect 3 run logs sshd.service

# processes: only those of the units and of programs under the root
mkdir -p "$root/sleeper"
printf 'package main\n\nimport "time"\n\nfunc main() { time.Sleep(5 * time.Minute) }\n' >"$root/sleeper/main.go"
CGO_ENABLED=0 go build -o "$work/bin/sleeper" "$root/sleeper/main.go"
"$work/bin/sleeper" &
mine=$!
sleep 300 &
other=$!
pids+=("$mine" "$other")
sleep 0.2
expect 0 j ps
[[ $(jq --argjson p "$mine" '[.data.processes[] | select(.pid == $p)] | length' <<<"$out") == 1 ]] || fail "own process missing: $out"
[[ $(jq --argjson p "$other" '[.data.processes[] | select(.pid == $p)] | length' <<<"$out") == 0 ]] || fail "foreign process listed: $out"
start=$(jq --argjson p "$mine" '.data.processes[] | select(.pid == $p) | .start' <<<"$out")
expect 3 run kill "$other"
expect 2 run kill 1
expect 2 run kill "$mine" --signal STOP
expect 4 api "{\"op\":\"kill\",\"pid\":$mine,\"start\":$((start + 1))}"
kill -0 "$mine" || fail "a refused kill must not signal"
expect 0 api "{\"op\":\"kill\",\"pid\":$mine,\"start\":$start}"
logged control.kill
wait "$mine" 2>/dev/null || true
if kill -0 "$mine" 2>/dev/null; then fail "the process must end"; fi
kill -0 "$other" || fail "the foreign process must live"

# debug
expect 0 run logs kombinat.service --lines 5
has "$out" "token=***"
expect 2 run logs kombinat.service --lines 100000
expect 4 j doctor
[[ $(jq -r '.data.checks[] | select(.name == "core") | .text' <<<"$out") == "kombinat v1" ]] || fail "doctor core: $out"
[[ $(jq -r '.data.checks[] | select(.name == "units") | .ok' <<<"$out") == false ]] || fail "doctor units: $out"
mkdir -p "$work/var/cache/modules"
printf x >"$work/var/cache/modules/app-cli"
expect 0 run clear-cache
logged control.cache
[[ ! -e $work/var/cache/modules/app-cli ]] || fail "cache"

# update: nothing new, then a good commit, then commits that must change nothing
expect 4 run update
has "$err" "nothing to update"
sed -i 's/v1/v2/' "$work/core/cmd/kombinat/main.go" "$work/modules/app/src/ui/main.go"
newer two
expect 0 j check
[[ $(jq -c '[.data.behind, .data.ahead, .data.commits[0].subject, .data.blocked]' <<<"$out") == '[1,0,"two",[]]' ]] || fail "check: $out"
[[ $(git -C "$work" rev-parse HEAD) == "$one" ]] || fail "check must not move the checkout"
echo dirty >>"$work/go.mod"
expect 4 run update
has "$err" "changed files: go.mod"
git -C "$work" checkout --quiet go.mod
echo active >"$root/updating"
expect 4 run update
has "$err" "an update is running"
echo inactive >"$root/updating"
: >"$root/calls"
expect 0 run update
logged control.update
expect 0 j progress
[[ $(jq -r '.data.state + " " + .data.step' <<<"$out") == "done done" ]] || fail "update: $out"
[[ $(git -C "$work" log -1 --format=%s) == two ]] || fail "the checkout must move"
[[ $("$work/bin/kombinat" version) == "kombinat v2" && $("$work/bin/app" 2>&1) == "app v2" ]] || fail "programs must be swapped"
grep -q -- '--user restart kombinat.service$' "$root/calls" || fail "only active units restart: $(cat "$root/calls")"
[[ ! -e $root/var/modules/control/build ]] || fail "the build directory must go"
[[ -z $(git -C "$work" status --porcelain) ]] || fail "an update must leave the checkout clean"
expect 0 run update --rebuild
expect 0 j progress
[[ $(jq -r .data.state <<<"$out") == 'done' ]] || fail "rebuild: $out"

one=$(git -C "$work" rev-parse HEAD)
# broken TEXT STEP: the remote's commit must fail at STEP and change nothing.
broken() {
  newer "$1"
  : >"$root/calls"
  expect 0 run update
  expect 0 j progress
  [[ $(jq -r '.data.state + " " + .data.step' <<<"$out") == "failed $2" ]] || fail "$1: $out"
  [[ $(git -C "$work" rev-parse HEAD) == "$one" && $("$work/bin/kombinat" version) == "kombinat v2" ]] || fail "$1 changed something"
  if grep -q -- '--user restart' "$root/calls"; then fail "$1 must not restart"; fi
}
printf 'broken\n' >>"$work/core/cmd/kombinat/main.go"
broken "does not build" build
git -C "$work" fetch --quiet origin
git -C "$work" reset --quiet --hard origin/main
git -C "$work" revert --no-edit HEAD >/dev/null
mkdir -p "$work/modules/bad"
touch "$work/modules/bad/x"
git -C "$work" add -A
broken "does not validate" check

# the brakes
printf '[allow]\nunits = false\nkill = false\nupdate = false\ncache = false\n' >"$root/config/control.local.toml"
expect 4 run restart
expect 4 run kill "$other"
expect 4 run update
expect 4 run clear-cache
has "$err" "allow.cache is off"
printf '[units]\nnames = ["bad name"]\n' >"$root/config/control.local.toml"
expect 5 run status
has "$err" units.names

printf '✓ control: standalone and mesh tests passed\n'
