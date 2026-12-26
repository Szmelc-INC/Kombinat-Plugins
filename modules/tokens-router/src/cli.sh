#!/bin/sh
# Tokens router CLI entrypoint: what the agents are and whether they can run. It starts nothing, changes nothing
# and never prints a key. What changes something is src/service.sh, run by the human in a terminal.
# Standalone: sh src/cli.sh [--json] COMMAND
# shellcheck disable=SC2016 # the single-quoted programs are jq, not shell
set -eu

here=$(cd "$(dirname "$0")" && pwd)
module=$(dirname "$here")
unit=kombinat-tokens-router.service

usage() {
  cat <<'EOF'
Usage: kombinat module run tokens-router -- [--json] COMMAND
  agents         the agents, their backend and whether each can run
  status         keys, the local endpoint and its service (asks only the local endpoint)
  snippet        what the human adds to the config of the fleet
  config         the config in use
  fleet-agents   the agents as the fleet reads them (JSON)
In a terminal, by the human: bash src/service.sh help
EOF
}
die() {
  code=$1
  shift
  printf 'tokens-router: %s\n' "$*" >&2
  exit "$code"
}

json=false
if [ "${1:-}" = --json ]; then
  json=true
  shift
fi
command=${1:-help}
[ $# -le 1 ] || die 2 "$command takes no arguments"
case $command in
  help | -h | --help)
    usage
    exit 0
    ;;
  install | uninstall | provider | key | logs)
    die 7 "$command is for the human, in a terminal: bash $here/service.sh $command"
    ;;
  agents | status | snippet | config | fleet-agents) ;;
  *)
    usage >&2
    exit 2
    ;;
esac
command -v jq >/dev/null || die 1 'jq is not on PATH'
given=${KOMBINAT_CONFIG:-}
[ -n "$given" ] || given='{}'
cfg=$(jq -n --slurpfile defaults "$here/defaults.json" --argjson given "$given" -f "$here/config.jq" 2>&1) ||
  die 5 "$(printf '%s\n' "$cfg" | sed 's/^jq: error[^:]*: //' | head -n 1)"
get() { printf '%s' "$cfg" | jq -r "$1"; }

# The root holds secrets/: the core's data directory is ROOT/var/modules/NAME; by hand it is above the module.
case ${KOMBINAT_DATA:-} in
  /*/var/modules/tokens-router) root=${KOMBINAT_DATA%/var/modules/tokens-router} ;;
  *) root=${KOMBINAT_ROOT:-$(dirname "$(dirname "$module")")} ;;
esac

# key_state BACKEND: none (needs no key), missing, unsafe (others can read it) or present. Never reads the key.
key_state() {
  name=$(get ".$1.key_file")
  if [ -z "$name" ]; then
    echo none
  elif [ ! -s "$root/secrets/$name" ]; then
    echo missing
  elif [ -n "$(find -L "$root/secrets/$name" -maxdepth 0 \( ! -type f -o -perm /077 \))" ]; then
    echo unsafe
  else
    echo present
  fi
}
endpoint_key=$(key_state endpoint)
public_key=$(key_state public)
router_key=$(key_state router)

# Every agent with what the fleet needs, and "missing" when it cannot run. The kind is "test" because the dispatcher
# takes such agents only when somebody names them; as "api" it would count them as a paid cloud and share prompts unasked.
agents=$(printf '%s' "$cfg" | jq -c --arg adapter "$here/adapter.sh" --arg secrets "$root/secrets/" --arg ek "$endpoint_key" --arg pk "$public_key" --arg rk "$router_key" '
  . as $c | .agents | map(
    $c[.backend] as $b | (if .backend == "endpoint" then $ek elif .backend == "router" then $rk else $pk end) as $key
    | {name, backend, model, timeout_seconds, url: $b.url, shares_prompts: true,
       description: ("Shares prompts with third parties. " + (.description // "")),
       missing: (if $b.url == "" then "\(.backend).url is empty"
                 elif $key == "missing" then "no key in secrets/\($b.key_file)"
                 elif $key == "unsafe" then "secrets/\($b.key_file) must be a file only its owner can read (chmod 600)"
                 else "" end),
       kind: "test",
       pool: ("tokens-router-" + .backend),
       command: (["bash", $adapter, "--url", $b.url, "--model", .model, "--timeout", (.timeout_seconds - 3 | tostring)]
                 + (if $b.key_file == "" then [] else ["--key-file", $secrets + $b.key_file] end))})')

case $command in
  config) printf '%s\n' "$cfg" ;;

  fleet-agents)
    # The fleet asks as the last hop of a chain of calls: no network and no other module here.
    printf '%s' "$agents" | jq -c 'map(select(.missing == "")
      | {name, description, kind, access: "read", tier: "read", command, timeout_seconds, pool})'
    ;;

  agents)
    if $json; then
      printf '%s' "$agents" | jq '{agents: map(del(.command))}'
    else
      printf 'Prompts given to these agents go to third parties that may train on them.\n'
      printf '%s' "$agents" | jq -r '.[] | "\(.name)  \(.backend)  \(.model)  " + (if .missing == "" then "ready" else .missing end)'
    fi
    ;;

  snippet)
    cat <<'EOF'
# config/fleet.local.toml: the fleet asks this module for its agents.
# Is there a [sources] table already? Add the name to its list.
[sources]
modules = ["tokens-router"]
EOF
    ;;

  status)
    command -v curl >/dev/null || die 1 'curl is not on PATH'
    url=$(get .endpoint.url)
    file=
    [ "$endpoint_key" != present ] || file=$root/secrets/$(get .endpoint.key_file)
    code=0
    models=$(bash "$here/adapter.sh" --url "$url" --models --timeout 5 ${file:+--key-file "$file"} 2>&1) || code=$?
    [ "$code" = 0 ] || { problem=$models models=0; }
    XDG_RUNTIME_DIR=${XDG_RUNTIME_DIR:-/run/user/$(id -u)}
    export XDG_RUNTIME_DIR
    service=absent
    file=${XDG_CONFIG_HOME:-$HOME/.config}/systemd/user/$unit
    if [ -f "$file" ]; then
      service=$(systemctl --user is-active "$unit" 2>/dev/null) || service=${service:-unknown}
    fi
    out=$(printf '%s' "$agents" | jq --arg url "$url" --arg ek "$endpoint_key" --arg pk "$public_key" --arg rk "$router_key" --argjson models "$models" \
      --arg problem "${problem:-}" --arg service "$service" --argjson cfg "$cfg" '
      {endpoint: {url: $url, key: $ek, answers: ($problem == ""), models: $models, problem: $problem},
       public: {url: $cfg.public.url, key: $pk}, router: {url: $cfg.router.url, key: $rk}, service: $service,
       agents: {ready: (map(select(.missing == "")) | length), all: length}}')
    if $json; then
      printf '%s\n' "$out"
    else
      printf '%s' "$out" | jq -r '
        "Local endpoint  \(.endpoint.url): " + (if .endpoint.answers then "answers, \(.endpoint.models) models" else .endpoint.problem end),
        "  key           \(.endpoint.key)",
        "  service       " + (if .service == "absent" then "not installed by this module" else .service end),
        "Public service  " + (if .public.url == "" then "off" else "\(.public.url) (not asked here)" end),
        "  key           \(.public.key)",
        "Router          \(.router.url) (not asked here)",
        "  key           \(.router.key)",
        "Agents          \(.agents.ready) of \(.agents.all) can run; prompts go to third parties"'
    fi
    ;;
esac
