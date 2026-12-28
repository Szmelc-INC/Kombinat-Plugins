#!/usr/bin/env bash
# Fleet tests: config checks, adapters and scan standalone, then the mesh with
# the worker (probes, stats, meter, now) and a module that ships an agent.
# Run by `make modules-test` with KOMBINAT_BIN set to the built core.
set -euo pipefail
here=$(cd "$(dirname "$0")/.." && pwd)
mods=$(cd "$here/.." && pwd)
bin=${KOMBINAT_BIN:?KOMBINAT_BIN must point at the built kombinat binary}
root=$(mktemp -d)
trap 'rm -rf "$root"' EXIT
export KOMBINAT_ROOT=$root NO_COLOR=1
unset KOMBINAT_DATA KOMBINAT_EVENTS KOMBINAT_CONFIG KOMBINAT_BUS
fail() {
  printf '✗ fleet: %s\n' "$*" >&2
  exit 1
}
expect() {
  local want=$1 rc=0
  shift
  out=$("$@" 2>"$root/.stderr") || rc=$?
  err=$(cat "$root/.stderr")
  [[ $rc == "$want" ]] || fail "$* exited $rc, want $want; stdout: $out; stderr: $err"
}

# ---- adapters ------------------------------------------------------------------------
if command -v shellcheck >/dev/null; then
  (cd "$here/adapters" && shellcheck -x ./*.sh) || fail "shellcheck of adapters/"
elif [[ ${KOMBINAT_REQUIRE_RUNTIMES:-} == 1 ]]; then
  fail "shellcheck is required (KOMBINAT_REQUIRE_RUNTIMES=1)"
fi
ad=$here/adapters
[[ $(printf 'hi there' | "$ad/echo.sh" --access read) == "hi there" ]] || fail "echo adapter"
expect 2 "$ad/echo.sh" --model -rf
expect 2 "$ad/echo.sh" --access root
expect 2 "$ad/echo.sh" --access
expect 2 "$ad/echo.sh" stray
# a fake claude shows the flags each access gets
mkdir -p "$root/fakebin"
for p in claude codex gemini; do
  printf '#!/bin/sh\nprintf "%%s|" "$@"\n' >"$root/fakebin/$p"
  chmod 755 "$root/fakebin/$p"
done
expect 0 env PATH="$root/fakebin:$PATH" "$ad/claude.sh" --access read --model sonnet --effort high
[[ $out == '-p|--no-session-persistence|--tools||--strict-mcp-config|--model|sonnet|--effort|high|' ]] || fail "claude read flags: $out"
expect 0 env PATH="$root/fakebin:$PATH" "$ad/claude.sh" --access full
[[ $out == *--dangerously-skip-permissions* && $out != *--tools* ]] || fail "claude full flags: $out"
expect 2 env PATH="$root/fakebin:$PATH" "$ad/ollama.sh" --access full --model m
expect 2 env PATH="$root/fakebin:$PATH" "$ad/gemini.sh" --effort high

# ---- standalone ----------------------------------------------------------------------
(cd "$here" && CGO_ENABLED=0 go build -o "$root/fl" ./src/cli)
fl() { (cd "$here" && KOMBINAT_DATA="$root/sa" "$root/fl" "$@"); }
expect 0 fl help
expect 0 fl --json agents
[[ $(jq -r '.agents[0].name' <<<"$out") == echo ]] || fail "default agent: $out"
[[ $(jq -r '.agents[0].command | join(" ")' <<<"$out") == "$here/adapters/echo.sh --access read" ]] || fail "composed command: $out"
[[ $(jq -r '.agents[0].adapter' <<<"$out") == echo ]] || fail "worker label: $out"
cfl() {
  local cfg=$1
  shift
  (cd "$here" && KOMBINAT_DATA="$root/sa" KOMBINAT_CONFIG=$cfg "$root/fl" "$@")
}
bad() { cfl "$1" agents; }
expect 5 bad '{"agents": [{"name": "x", "driver": "claude", "access": "full", "tier": "read"}]}'
[[ $err == *"tier exec"* ]] || fail "full needs exec: $err"
expect 5 bad '{"agents": [{"name": "x", "driver": "ollama", "model": "m", "access": "full", "tier": "exec"}]}'
expect 5 bad '{"agents": [{"name": "x", "driver": "claude", "command": ["cat"], "tier": "read"}]}'
expect 5 bad '{"agents": [{"name": "x", "driver": "claude", "model": "--evil", "tier": "read"}]}'
expect 5 bad '{"agents": [{"name": "x", "command": ["cat"], "tier": "read", "pass_env": ["OPENAI_API_KEY"]}]}'
expect 5 bad '{"discover": {"ollama_url": "http://127.0.0.1:1@evil.example/"}}'
expect 5 bad '{"meter": {"caps": ["claude=5"]}}'
expect 0 cfl '{"agents": [{"name": "gone", "command": ["no-such-program-x"], "tier": "read"}]}' --json agents --all
[[ $(jq -r '.agents[0].found' <<<"$out") == false && $(jq -r '.agents[0].missing' <<<"$out") == *no-such-program-x* ]] || fail "missing program: $out"

# scan: fake harnesses on PATH, no Ollama
scan() { (cd "$here" && PATH="$root/fakebin:$PATH" KOMBINAT_DATA="$root/sa" KOMBINAT_CONFIG='{"discover": {"ollama_url": ""}}' "$root/fl" "$@"); }
expect 0 scan --json scan
[[ $(jq -r '[.found[].name] | join(",")' <<<"$out") == "claude,claude-full,codex,codex-full,gemini,gemini-full" ]] || fail "scan: $out"
[[ $(jq -r '.written' <<<"$out") == false && ! -e $root/sa/discovered.json ]] || fail "scan without --write kept something"
KOMBINAT_ACTOR=agent-x expect 7 scan scan --write
[[ ! -e $root/sa/discovered.json ]] || fail "a refused scan --write wrote"
expect 0 scan scan --write
[[ $(stat -c %a "$root/sa/discovered.json") == 600 ]] || fail "discovered.json mode"
expect 0 scan --json agents
[[ $(jq -r '[.agents[] | "\(.name):\(.source):\(.tier)"] | join(",")' <<<"$out") == "echo:config:read,claude:discovered:read,claude-full:discovered:exec,codex:discovered:read,codex-full:discovered:exec,gemini:discovered:read,gemini-full:discovered:exec" ]] || fail "merged registry: $out"
# config wins a name; disabled hides one
PATH="$root/fakebin:$PATH" expect 0 cfl '{"registry": {"disabled": ["codex-full"]}, "agents": [{"name": "claude", "command": ["cat"], "tier": "write"}]}' --json agents
[[ $(jq -r '[.agents[] | select(.name == "claude") | "\(.source):\(.tier)"] | join(",")' <<<"$out") == "config:write" ]] || fail "config must win: $out"
[[ $(jq -r '.warnings | join(";")' <<<"$out") == *"claude from discovered is shadowed by config"* ]] || fail "shadow warning: $out"
[[ $(jq -r '[.agents[].name] | index("codex-full")' <<<"$out") == null ]] || fail "disabled agent listed: $out"
expect 0 scan scan --clear
[[ $(cat "$root/sa/discovered.json") == "[]" ]] || fail "scan --clear"
expect 5 fl probe echo
[[ $err == *"fleet:*"* ]] || fail "probe without a bus must name the grant: $err"
expect 3 fl show nobody

# ---- mesh: fleet, worker and a module shipping an agent ------------------------------
mkdir -p "$root/modules" "$root/config"
for m in fleet worker; do cp -R "$mods/$m" "$root/modules/$m"; done
core_cfg=$("$bin" --json config show fleet)
for k in registry sources discover probe stats meter gates agents; do
  diff <(jq -S ".$k" <<<"$core_cfg") <("$root/fl" config | jq -S ".$k") >/dev/null || fail "config.default.toml and the Go defaults disagree on $k"
done
# kit: a module that ships one agent and one it may not
kit=$root/modules/kit
mkdir -p "$kit/src" "$kit/locales"
cat >"$kit/module.json" <<'EOF'
{"name": "kit", "display_name": "Kit", "version": "0.1.0", "description": "Ships agents for the fleet test.",
 "depends": [], "provides": {"api": [], "events": [], "capabilities": [], "config": ["enabled"]},
 "entrypoints": {"api": false, "cli": true, "ui": false, "worker": false}, "locales": ["en", "pl"]}
EOF
printf 'enabled = false\n' >"$kit/config.default.toml"
for f in MODULE.md ASSERTIONS.md; do printf '# Kit\n' >"$kit/$f"; done
printf -- '---\nname: kit\ndescription: Ships agents for the fleet test.\nlicense: MIT\n---\n\n# Kit\n' >"$kit/SKILL.md"
for l in en pl; do printf '{"module.kit.title": "Kit", "module.kit.description": "Test."}\n' >"$kit/locales/$l.json"; done
cat >"$kit/src/cli.sh" <<'EOF'
#!/bin/sh
# The core runs a shell entrypoint with POSIX sh: no bashisms here.
[ "$*" = "--json fleet-agents" ] || exit 2
printf '[{"name": "kit-cat", "command": ["cat"], "tier": "read", "pool": "kit"}]\n'
EOF
chmod 755 "$kit/src/cli.sh"
"$bin" module check >/dev/null 2>&1 || fail "module check: $("$bin" module check 2>&1)"
for m in fleet worker kit; do "$bin" module enable "$m" >/dev/null 2>&1; done
run() { "$bin" module run fleet -- "$@"; }
wk() { "$bin" module run worker -- "$@"; }
expect 5 run probe echo
printf '[modules]\ngrants = ["worker:*", "fleet:*"]\n' >"$root/config/core.toml"
cat >"$root/config/fleet.toml" <<'EOF'
[sources]
modules = ["kit"]
[meter]
caps = ["echo=2/10"]
EOF
expect 0 run --json agents
[[ $(jq -r '[.agents[] | "\(.name):\(.source)"] | join(",")' <<<"$out") == "echo:config,kit-cat:module:kit" ]] || fail "module agent: $out"
# the worker's own list has only its cat echo: what runs comes from the registry
printf '[[agents]]\nname = "echo"\ncommand = ["false"]\ntier = "read"\n' >"$root/config/worker.toml"

expect 0 run --json probe echo
[[ $(jq -r '.verdict' <<<"$out") == pending && $(jq -r '.job' <<<"$out") == 1 ]] || fail "probe: $out"
expect 0 run --json now
[[ $(jq -r '.[0] | "\(.agent):\(.queued)"' <<<"$out") == "echo:1" ]] || fail "now: $out"
expect 0 wk run --once
expect 0 run --json probes
[[ $(jq -r '.[0].verdict' <<<"$out") == ready ]] || fail "probe verdict: $out"
expect 3 run probe nobody
log=$("$bin" --json log --action fleet)
[[ $(jq -r '[.[].action] | join(",")' <<<"$log") == "fleet.probe.requested,fleet.probe.checked" ]] || fail "fleet events: $log"
if "$bin" --json log --action fleet | grep -q 'READY'; then fail "a probe answer reached an event"; fi
[[ $("$bin" --json log --action worker.enqueued | jq -r '.[0].payload.requested_by') == module:fleet ]] || fail "probe requester"

expect 0 run --json stats
[[ $(jq -r '.agents[] | select(.agent == "echo") | "\(.enqueued):\(.done):\(.success):\(.last_probe)"' <<<"$out") == "1:1:1:ready" ]] || fail "stats: $out"
wk enqueue echo --prompt again >/dev/null
expect 0 run --json meter
[[ $(jq -r '.pools[] | select(.pool == "echo") | "\(.hour)/\(.per_hour):\(.state)"' <<<"$out") == "2/2:out" ]] || fail "meter cap: $out"
[[ $(jq -r '.pools[] | select(.pool == "kit") | .state' <<<"$out") == ok ]] || fail "meter kit: $out"
# an agent only a module ships: fleet -> worker -> fleet -> kit, the deepest chain the core allows
expect 0 run --json probe kit-cat
kid=$(jq -r .job <<<"$out")
[[ $(wk --json show "$kid" | jq -r '"\(.source):\(.adapter):\(.command[0])"') == "fleet:module:kit:kit:cat" ]] || fail "kit-cat job: $(wk --json show "$kid")"
expect 0 wk run --once
expect 0 run --json probes
[[ $(jq -r --argjson id "$kid" 'map(select(.job == $id))[0].verdict' <<<"$out") == ready ]] || fail "kit-cat probe: $out"
# per-job values are for driver agents only
expect 0 cfl '{"agents": [{"name": "m", "driver": "ollama", "model": "a", "models": ["a", "b:7b"], "tier": "read"}]}' --json show m
[[ $(jq -c .models <<<"$out") == '["a","b:7b"]' ]] || fail "models: $out"
expect 5 cfl '{"agents": [{"name": "m", "command": ["cat"], "models": ["a"], "tier": "read"}]}' agents
expect 5 cfl '{"agents": [{"name": "m", "driver": "ollama", "model": "a", "models": ["-rf"], "tier": "read"}]}' agents
expect 5 cfl '{"agents": [{"name": "m", "driver": "ollama", "model": "a", "efforts": ["x", "x"], "tier": "read"}]}' agents
printf 'Fleet tests passed.\n'
