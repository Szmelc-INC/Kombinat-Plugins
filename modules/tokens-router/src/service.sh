#!/usr/bin/env bash
# The human's side of the tokens router: the local endpoint (FreeLLMAPI, MIT) as a systemd user service, provider
# keys and the endpoint's key. Run it in a terminal, never through the core: bash modules/tokens-router/src/service.sh
# It touches only what carries this module's mark; an endpoint somebody else set up is used, never changed.
# shellcheck disable=SC2016 # the single-quoted programs are jq, not shell
set -euo pipefail
LC_ALL=C # ranges such as [!-~] mean ASCII, whatever the locale
umask 077

# The upstream version: a commit, whose hash covers every file in it; npm checks each package against its lock file.
SOURCE=https://github.com/tashfeenahmed/freellmapi.git
VERSION=v0.16.14
COMMIT=5127fee51ba97ad112915ebe227ba13df461a266

here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
module=$(dirname "$here")
root=${KOMBINAT_ROOT:-$(dirname "$(dirname "$module")")}
home=${XDG_DATA_HOME:-$HOME/.local/share}/kombinat-tokens-router
units=${XDG_CONFIG_HOME:-$HOME/.config}/systemd/user
unit=kombinat-tokens-router.service
mark='# Installed by the Kombinat module tokens-router.'
export XDG_RUNTIME_DIR=${XDG_RUNTIME_DIR:-/run/user/$(id -u)}

usage() {
  cat <<EOF
Usage: bash src/service.sh COMMAND
  install                    download FreeLLMAPI $VERSION, build it and run it as a user service
  provider PLATFORM [LABEL]  give the service a provider's key (typed without echo, or on stdin)
  key [endpoint|public|router]  keep the key of an endpoint that already runs (typed without echo, or on stdin)
  status                     keys, the endpoint, the service
  logs [-f]                  the service's journal
  uninstall                  remove the service and its program; its data stays
EOF
}
die() { # die CODE TEXT
  printf 'tokens-router: %s\n' "$2" >&2
  exit "$1"
}
say() { printf '%s\n' "$*"; }
need() {
  local p
  for p in "$@"; do command -v "$p" >/dev/null || die 1 "$p is not on PATH"; done
}
# confirm WORD: the human types it at the terminal itself, not on stdin.
confirm() {
  local got=''
  { exec 3<>/dev/tty; } 2>/dev/null || die 7 "this needs the human at a terminal"
  printf 'Type %s to go on: ' "$1" >&3
  IFS= read -r got <&3 || true
  exec 3>&-
  [[ $got == "$1" ]] || die 4 "nothing was changed"
}
# read_key TEXT: one key into $key, without echo at a terminal.
read_key() {
  key=''
  if [[ -t 0 ]]; then
    printf '%s: ' "$1" >&2
    IFS= read -rs key || true
    printf '\n' >&2
  else
    IFS= read -r key || true
  fi
  key=${key%$'\r'}
  [[ $key =~ ^[!-~]{8,1000}$ ]] || die 2 "that is not a key: 8 to 1000 characters without spaces, on one line"
}

load_config() {
  need jq
  local bin=${KOMBINAT_BIN:-$root/bin/kombinat}
  if [[ -z ${KOMBINAT_CONFIG:-} ]]; then
    [[ -x $bin ]] || bin=$(command -v kombinat) || die 5 "no kombinat program to read the config with; set KOMBINAT_BIN"
    KOMBINAT_CONFIG=$(KOMBINAT_ROOT=$root "$bin" --json config show tokens-router) || die 5 "the config cannot be read"
  fi
  export KOMBINAT_CONFIG
  cfg=$(KOMBINAT_ROOT=$root sh "$here/cli.sh" config) || exit 5
  url=$(jq -r .endpoint.url <<<"$cfg")
  origin=$(sed -E 's#^(http://[^/]+).*#\1#' <<<"$url")
  port=${origin##*:}
}
# secret_file BACKEND: the path of its key file.
secret_file() {
  local name
  name=$(jq -r --arg b "$1" '.[$b].key_file' <<<"$cfg")
  [[ -n $name ]] || die 5 "$1.key_file is empty in the config: this backend uses no key"
  printf '%s/secrets/%s' "$root" "$name"
}
write_secret() { # write_secret FILE, the key on stdin
  mkdir -p "$root/secrets"
  cat >"$1.tmp"
  chmod 600 "$1.tmp"
  mv "$1.tmp" "$1"
}

ours() { [[ -f $home/.tokens-router && -f $units/$unit && $(head -n 1 "$units/$unit") == "$mark" ]]; }
need_ours() { ours || die 3 "this module has no service installed here"; }
# Reads the kernel's table of listening sockets, so nothing is sent to whoever listens.
port_busy() {
  local hex
  printf -v hex '%04X' "$((10#$port))"
  cat /proc/net/tcp /proc/net/tcp6 2>/dev/null | awk -v p=":$hex" '$4 == "0A" && substr($2, length($2) - 4) == p {f = 1} END {exit !f}'
}
# Refuses when there is anything here that this module did not make.
refuse_foreign() {
  local f others
  local hint="to use it, set endpoint.url and run: bash $here/service.sh key"
  if [[ -e $home || -L $home ]] && [[ ! -f $home/.tokens-router ]]; then die 4 "$home exists and is not this module's; nothing was changed"; fi
  if [[ -e $units/$unit || -L $units/$unit ]] && [[ $(head -n 1 "$units/$unit" 2>/dev/null) != "$mark" ]]; then
    die 4 "$units/$unit exists and is not this module's; nothing was changed"
  fi
  for f in "$units"/*[fF]ree[lL][lL][mM][aA][pP][iI]*; do
    [[ ! -e $f && ! -L $f ]] || die 4 "a FreeLLMAPI service is already set up here (${f##*/}); $hint"
  done
  others=$(systemctl --user list-unit-files --no-legend --no-pager '*freellmapi*' 2>/dev/null | awk '{print $1; exit}') || true
  [[ -z $others ]] || die 4 "a FreeLLMAPI service is already set up here ($others); $hint"
  if port_busy && ! { ours && systemctl --user --quiet is-active "$unit"; }; then
    die 4 "something already listens on port $port; $hint, or choose a free port in endpoint.url"
  fi
}

wait_up() { # up to TOKENS_ROUTER_WAIT seconds (the tests shorten it)
  local i
  for ((i = 0; i < ${TOKENS_ROUTER_WAIT:-60}; i++)); do
    if curl -q -g -fsS --noproxy '*' -m 2 -o /dev/null "$origin/api/ping" 2>/dev/null; then return 0; fi
    sleep 1
  done
  return 1
}
# The service's own key for its users, asked for with the account made at install. No secret becomes an argument.
fetch_key() {
  local token got
  token=$(curl -q -g -fsS --noproxy '*' -m 10 -H 'Content-Type: application/json' --data-binary "@$home/admin.json" "$origin/api/auth/login" | jq -er .token) ||
    die 1 "the service does not accept its own account"
  got=$(curl -q -g -fsS --noproxy '*' -m 10 -H @<(printf 'Authorization: Bearer %s\n' "$token") "$origin/api/settings/api-key" | jq -er .apiKey) ||
    die 1 "the service gave no key"
  printf '%s\n' "$got" | write_secret "$1"
  sha256sum <"$1" >"$home/key.sha256"
}

build() {
  local dir=$home/build clean
  # Neither the human's environment nor their git and npm settings reach the build.
  clean=(env -i "PATH=$PATH" "HOME=$home/build-home" LANG=C.UTF-8 GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_SYSTEM=/dev/null GIT_TERMINAL_PROMPT=0
    npm_config_registry=https://registry.npmjs.org/ npm_config_audit=false npm_config_fund=false npm_config_update_notifier=false npm_config_loglevel=error)
  rm -rf "${home:?}/build" "${home:?}/build-home"
  mkdir -p "$dir" "$home/build-home"
  say "Downloading $VERSION ($COMMIT)..."
  "${clean[@]}" git -C "$dir" init -q
  "${clean[@]}" git -C "$dir" fetch -q --depth 1 "$SOURCE" "$COMMIT"
  "${clean[@]}" git -C "$dir" checkout -q --detach FETCH_HEAD
  [[ $("${clean[@]}" git -C "$dir" rev-parse HEAD) == "$COMMIT" ]] || die 1 "the download is not commit $COMMIT; nothing was built"
  jq -e '[.packages | to_entries[] | select(.key | test("(^|/)node_modules/")) | .value | select(.link != true and .inBundle != true)]
    | length > 0 and all((.resolved // "" | startswith("https://registry.npmjs.org/")) and (.integrity // "" | startswith("sha512-")))' \
    "$dir/package-lock.json" >/dev/null || die 1 "the lock file names a package without a checksum; nothing was built"
  say "Building (several minutes)..."
  # Install scripts of packages stay off; the one that is needed compiles from the checked source.
  (
    cd "$dir"
    "${clean[@]}" npm ci --ignore-scripts
    "${clean[@]}" npm_config_build_from_source=true npm rebuild better-sqlite3
    "${clean[@]}" npm run build
    "${clean[@]}" npm prune --omit=dev --ignore-scripts
  )
  [[ -f $dir/server/dist/index.js ]] || die 1 "the build made no server"
  printf '%s\n' "$COMMIT" >"$dir/.built"
  rm -rf "${home:?}/build-home" "${home:?}/app"
  mv "$dir" "$home/app"
}

install_service() {
  local file node
  [[ $(id -u) != 0 ]] || die 7 "run it as your own user, not as root"
  need curl git node npm make g++ python3 openssl systemctl awk sha256sum
  node -e 'const [a, b] = process.versions.node.split(".").map(Number); process.exit((a > 20 || (a === 20 && b >= 18)) && a < 25 ? 0 : 1)' ||
    die 1 "FreeLLMAPI $VERSION needs Node.js from 20.18 to 24"
  node=$(node -p process.execPath)
  [[ $home$node =~ ^[A-Za-z0-9/._+-]+$ ]] || die 1 "the paths of the service and of node may hold only letters, digits and /._+-"
  [[ $origin != *'[::1]'* ]] || die 5 "the service listens on 127.0.0.1: use that in endpoint.url"
  refuse_foreign
  file=$(secret_file endpoint)
  if [[ -e $file ]] && ! { [[ -f $home/key.sha256 ]] && sha256sum --status -c "$home/key.sha256" <"$file"; }; then
    die 4 "secrets/${file##*/} already holds the key of another endpoint; move it away or set another endpoint.key_file"
  fi
  say "FreeLLMAPI $VERSION will be downloaded from GitHub and npm, built in $home"
  say "and run as the user service $unit on $origin. Prompts sent to it go to third parties."
  confirm install
  mkdir -p "$home/data" "$units"
  chmod 700 "$home"
  : >"$home/.tokens-router"
  [[ -f $home/app/.built && $(<"$home/app/.built") == "$COMMIT" ]] || build
  [[ -s $home/env ]] || printf 'ENCRYPTION_KEY=%s\n' "$(openssl rand -hex 32)" >"$home/env"
  [[ -s $home/admin.json ]] || openssl rand -hex 16 | jq -R '{email: "admin@kombinat.local", password: .}' >"$home/admin.json"
  jq '{admin: .}' "$home/admin.json" >"$home/start.json"
  cat >"$units/$unit" <<EOF
$mark
[Unit]
Description=Kombinat tokens router: FreeLLMAPI $VERSION

[Service]
WorkingDirectory=$home/app
Environment=NODE_ENV=production HOST=127.0.0.1 PORT=$port FREELLMAPI_UPDATE_CHECK=off
Environment=FREEAPI_ENV_PATH=$home/env FREEAPI_DB_PATH=$home/data/freellmapi.db FREEAPI_CONFIG_PATH=$home/start.json
ExecStart=$node server/dist/index.js
Restart=on-failure
RestartSec=5
UMask=0077
NoNewPrivileges=true

[Install]
WantedBy=default.target
EOF
  systemctl --user daemon-reload
  systemctl --user --quiet enable "$unit"
  systemctl --user restart "$unit"
  wait_up || die 1 "the service does not answer on $origin; see: bash $here/service.sh logs"
  fetch_key "$file"
  say "✓ FreeLLMAPI answers on $origin; its key is in secrets/${file##*/}."
  say "  Dashboard: $origin, account admin@kombinat.local, password in $home/admin.json"
  say "  Next: bash $here/service.sh provider PLATFORM (for example groq, google, openrouter)"
}

# The config the service reads at start, without any key in it.
reset_start() { jq '{admin: .}' "$home/admin.json" >"$home/start.json"; }

provider() {
  local platform=${1:-} label=${2:-kombinat}
  [[ $platform =~ ^[a-z][a-z0-9-]{1,40}$ && $platform != custom ]] || die 2 "name the platform as FreeLLMAPI does, for example groq"
  [[ $label =~ ^[A-Za-z0-9._-]{1,40}$ ]] || die 2 "the label may hold letters, digits and ._-"
  need curl systemctl
  need_ours
  read_key "Key for $platform"
  # The service reads the key once at start and keeps it encrypted; the file is emptied right after.
  trap reset_start EXIT
  printf '%s' "$key" | jq -R --arg p "$platform" --arg l "$label" --slurpfile a "$home/admin.json" \
    '{admin: $a[0], keys: [{platform: $p, label: $l, key: .}]}' >"$home/start.json"
  key=''
  systemctl --user restart "$unit" || true
  if ! wait_up; then
    reset_start
    systemctl --user restart "$unit" || true
    wait_up || die 1 "the service does not start any more; see: bash $here/service.sh logs"
    die 1 "the service did not take the key (is $platform a platform it knows?); it runs as before"
  fi
  say "✓ The service has a key for $platform ($label). It checks the key itself: see $origin"
}

keep_key() {
  local backend=${1:-endpoint} file had=''
  [[ $backend == endpoint || $backend == public || $backend == router ]] || die 2 "key takes endpoint, public or router"
  file=$(secret_file "$backend")
  [[ ! -L $file && (! -e $file || -f $file) ]] || die 4 "secrets/${file##*/} is not a plain file"
  [[ ! -e $file ]] || had=' (the old one was replaced)'
  read_key "Key for the $backend service"
  printf '%s\n' "$key" | write_secret "$file"
  key=''
  say "✓ The key is in secrets/${file##*/}$had."
}

logs() {
  need journalctl
  need_ours
  case ${1:-} in
    -f) exec journalctl --user -u "$unit" -n 50 -f ;;
    '') exec journalctl --user -u "$unit" -n 200 --no-pager ;;
    *) die 2 "logs takes -f or nothing" ;;
  esac
}

uninstall_service() {
  local name
  need systemctl sha256sum
  need_ours
  say "The service $unit and its program will be removed."
  confirm uninstall
  systemctl --user --quiet disable --now "$unit" || die 1 "systemd did not stop the service; nothing was removed"
  rm -f "${units:?}/${unit:?}"
  systemctl --user daemon-reload
  rm -rf "${home:?}/app" "${home:?}/build" "${home:?}/build-home"
  name=$(jq -r .endpoint.key_file <<<"$cfg")
  # Only the key this service gave; one the human put there stays.
  if [[ -n $name && -f $root/secrets/$name && -f $home/key.sha256 ]] && sha256sum --status -c "$home/key.sha256" <"$root/secrets/$name"; then
    rm -f "${root:?}/secrets/${name:?}"
  fi
  rm -f "${home:?}/key.sha256"
  say "✓ The service is gone. Its data and the encrypted provider keys stay in $home;"
  say "  delete that directory when you do not want them any more."
}

command=${1:-help}
case $command in
  help | -h | --help)
    usage
    exit 0
    ;;
  install | uninstall | provider | key | logs | status) shift ;;
  *)
    usage >&2
    exit 2
    ;;
esac
# A run through the core has an actor; only the human's own terminal has none.
[[ -z ${KOMBINAT_ACTOR:-} ]] || die 7 "$command is for the human, in a terminal: bash $here/service.sh $command"
case $command in
  provider) (($# >= 1 && $# <= 2)) || die 2 "provider takes PLATFORM [LABEL]" ;;
  key | logs) (($# <= 1)) || die 2 "too many arguments" ;;
  *) (($# == 0)) || die 2 "$command takes no arguments" ;;
esac
load_config
case $command in
  install) install_service ;;
  uninstall) uninstall_service ;;
  provider) provider "$@" ;;
  key) keep_key "$@" ;;
  logs) logs "$@" ;;
  status) KOMBINAT_ROOT=$root exec sh "$here/cli.sh" status ;;
esac
