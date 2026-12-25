#!/bin/sh
# services CLI: writes, checks and removes the systemd user units of this Kombinat root. No root needed.
# Inside the mesh the core sets KOMBINAT_CFG_*, KOMBINAT_ACTOR, KOMBINAT_DATA and KOMBINAT_EVENTS.
# Standalone: sh modules/services/src/cli.sh COMMAND
# A run may be a child of the very core it acts on: whatever stops the core is handed to
# systemd-run with a short delay, after everything else is done, so the answer gets out first.
# shellcheck disable=SC2016 # single quotes hold jq programs with their own variables
set -eu
export LC_ALL=C SYSTEMD_COLORS=0 SYSTEMD_PAGER='' # C: ranges in patterns mean ASCII
# A module run gets no session variables; without this one systemctl --user does not find its systemd.
if [ -z "${XDG_RUNTIME_DIR:-}" ] && [ -d "/run/user/$(id -u)" ]; then
  XDG_RUNTIME_DIR=/run/user/$(id -u)
  export XDG_RUNTIME_DIR
fi

module=$(cd "$(dirname "$0")/.." && pwd)
root=${KOMBINAT_CFG_ROOT_DIR:-$(cd "$module/../.." && pwd)}
dir=${KOMBINAT_CFG_UNITS_DIR:-${XDG_CONFIG_HOME:-${HOME:-}/.config}/systemd/user}
core=kombinat.service
web=kombinat-web.service
MARK='# Written by the Kombinat plugin "services".'
json=
notes=

usage() {
  cat <<'USAGE'
Usage: services [--json] COMMAND
  install                       write the units, start them now and with the system (human only)
  status                        the units, whose they are, lingering, and what stands in the way
  logs [core|web] [--lines N]   the newest journal lines, 100 by default, at most 2000
  restart [core|web]            restart what runs, one second later (human only)
  uninstall                     stop the units and remove them; data stays (human only)
  help                          print this help
Exit codes: 0 done, 1 failed, 2 usage, 3 not installed or not running, 4 refused, nothing changed,
5 config, 6 systemd does not answer or failed, 7 for the human only.
USAGE
}

die() { # die CODE MESSAGE
  if [ -n "$json" ]; then
    jq -nc --arg m "$2" --argjson c "$1" '{ok: false, error: {code: $c, message: $m}}'
  else
    printf 'services: %s\n' "$2" >&2
  fi
  exit "$1"
}

note() { # note TEXT: one more line for the end of the answer
  notes="$notes$1
"
}

answer() { # answer TEXT
  text="$1
$notes"
  if [ -n "$json" ]; then jq -nc --arg t "$text" '{ok: true, data: {text: $t}}'; else printf '%s' "$text"; fi
}

event() { # event ACTION SUMMARY
  [ -z "${KOMBINAT_EVENTS:-}" ] || jq -nc --arg a "services.$1" --arg s "$2" '{action: $a, summary: $s}' >>"$KOMBINAT_EVENTS"
}

human() { # only the core sets KOMBINAT_ACTOR, so a run by hand counts as the human
  [ -n "${KOMBINAT_ACTOR:-}" ] || return 0
  printf '%s' "${KOMBINAT_CONFIG:-"{}"}" | jq -e --arg a "$KOMBINAT_ACTOR" \
    '(.gates.human_actors // ["cli", "web", "tui"]) | index($a) != null' >/dev/null || die 7 "only the human changes services"
}

prop() { systemctl --user show "$1" --property="$2" --value 2>/dev/null || true; } # prop UNIT PROPERTY

is_wsl() { grep -qi microsoft /proc/sys/kernel/osrelease 2>/dev/null; }

# systemd_answers: this user's systemd answers and reads units from $dir; otherwise $why says what to do.
systemd_answers() {
  why=
  if ! paths=$(systemctl --user show --property=UnitPath --value 2>/dev/null) || [ -z "$paths" ]; then
    why="systemd does not answer for this user"
    if is_wsl && [ ! -d /run/systemd/system ]; then
      why='this WSL runs without systemd: put the lines "[boot]" and "systemd=true" into /etc/wsl.conf, close your work in WSL, run "wsl --shutdown" on Windows and open WSL again'
    fi
    return 1
  fi
  case " $paths " in *" $dir "*) return 0 ;; esac
  why="this user's systemd does not read $dir: set units.dir to its directory for own units"
  return 1
}

need_systemd() { systemd_answers || die 6 "$why"; }

check_config() {
  for v in "$root" "$dir"; do
    case $v in
      /*) ;;
      *) die 5 "root.dir and units.dir must be absolute paths" ;;
    esac
    case $v in *[!A-Za-z0-9_./@+-]*) die 5 "$v: a unit takes only letters, digits and _ . / @ + - in a path" ;; esac
  done
  case ${KOMBINAT_CFG_UNITS_PATH:-/} in
    [!/]* | *:[!/]* | *[!A-Za-z0-9_./@+:-]*) die 5 "units.path must be absolute directories joined by colons" ;;
  esac
}

# ---- unit files ---------------------------------------------------------------------------

# unit_path: PATH for the units. The core finds go, php and every agent on its own PATH, so the PATH of
# the first install is kept. Windows directories are slow to search from WSL and stay out.
unit_path() {
  if [ -n "${KOMBINAT_CFG_UNITS_PATH:-}" ]; then
    printf '%s' "$KOMBINAT_CFG_UNITS_PATH"
    return
  fi
  if [ "$(whose "$core")" = ours ]; then
    sed -n 's/^Environment=PATH=//p' "$dir/$core"
    return
  fi
  kept=
  old_ifs=$IFS
  IFS=:
  set -f
  for p in ${PATH:-} /usr/local/bin /usr/bin /bin; do
    case $p in '' | [!/]* | *[!A-Za-z0-9_./@+-]* | /mnt/[a-z]/*) continue ;; esac
    case ":$kept:" in *":$p:"*) continue ;; esac
    if [ -d "$p" ]; then kept=${kept:+$kept:}$p; fi
  done
  set +f
  IFS=$old_ifs
  printf '%s' "$kept"
}

body() { # body UNIT PATH
  if [ "$1" = "$core" ]; then
    printf '[Unit]\nDescription=Kombinat: core\n'
    exec_start="$root/bin/kombinat serve"
  else
    printf '[Unit]\nDescription=Kombinat: web interface\nAfter=%s\nWants=%s\n' "$core" "$core"
    exec_start=$root/bin/interfaces-web
  fi
  cat <<UNIT

[Service]
Environment=KOMBINAT_ROOT=$root
Environment=PATH=$2
WorkingDirectory=$root
ExecStart=$exec_start
Restart=on-failure
RestartSec=5

[Install]
WantedBy=default.target
UNIT
}

digest() { sha256sum | cut -d ' ' -f 1; }

render() { # render UNIT PATH: two comment lines, the second one tells later whether a hand changed the rest
  printf '%s Own changes go into: systemctl --user edit %s\n# sha256 %s\n' "$MARK" "$1" "$(body "$1" "$2" | digest)"
  body "$1" "$2"
}

# whose UNIT: missing, ours, edited (ours, then changed by hand), other-root, elsewhere (systemd has it from
# another directory) or foreign.
whose() {
  f=$dir/$1
  if [ -L "$f" ]; then
    echo foreign
  elif [ ! -e "$f" ]; then
    frag=$(prop "$1" FragmentPath)
    if [ -n "$frag" ] && [ "$frag" != "$f" ]; then echo elsewhere; else echo missing; fi
  elif [ "$(head -n 1 "$f" | cut -c "1-${#MARK}")" != "$MARK" ]; then
    echo foreign
  elif ! grep -qxF "Environment=KOMBINAT_ROOT=$root" "$f"; then
    echo other-root
  elif [ "$(sed -n '2s/^# sha256 //p' "$f")" != "$(tail -n +3 "$f" | digest)" ]; then
    echo edited
  else
    echo ours
  fi
}

# by_hand UNIT: prints the pid of a server of this root that was started outside its unit.
by_hand() {
  if [ "$1" = "$core" ]; then
    f=$root/var/run/api.json
    name=kombinat
  else
    f=$root/var/modules/interfaces-web/ui.json
    name=interfaces-web
  fi
  pid=$(jq -r '.pid | numbers' "$f" 2>/dev/null) || return 0
  if [ -n "$pid" ] && [ "$(cat "/proc/$pid/comm" 2>/dev/null)" = "$name" ] && [ "$(prop "$1" MainPID)" != "$pid" ]; then
    echo "$pid"
  fi
}

on_windows_disk() {
  case $(stat -f -c %T "$root" 2>/dev/null) in v9fs | 9p | drvfs) return 0 ;; esac
  return 1
}

lingers() { loginctl show-user "$(id -u)" --property=Linger --value 2>/dev/null || true; }

later() { # later COMMAND: runs it as a unit of its own in a second, outside this run and outside the core
  systemd-run --user --quiet --collect --on-active=1s --timer-property=AccuracySec=100ms -- sh -c "$1" >/dev/null 2>&1
}

# ---- commands -----------------------------------------------------------------------------

undo() { # undo MESSAGE: puts the directory back as it was
  for u in $changed; do
    rm -f "${dir:?}/.${u:?}.new"
    if [ -e "$tmp/old-$u" ]; then
      cat "$tmp/old-$u" >"$dir/$u"
    else
      systemctl --user disable "$u" >/dev/null 2>&1 || true
      rm -f "${dir:?}/${u:?}"
    fi
  done
  systemctl --user daemon-reload >/dev/null 2>&1 || true
  die 6 "$1; the unit files are as they were"
}

install_it() {
  human
  need_systemd
  [ -x "$root/bin/kombinat" ] || die 4 "$root/bin/kombinat is missing: build the core first (make build)"
  if on_windows_disk; then
    die 4 "$root is on a Windows disk, where the database is slow and not safe: clone Kombinat into the Linux file system, for example ~/kombinat"
  fi
  units=$core
  if [ -x "$root/bin/interfaces-web" ]; then
    units="$core $web"
  else
    note "No bin/interfaces-web here, so there is no unit for the web interface: build it (see its MODULE.md) and install again."
  fi
  tmp=$(mktemp -d)
  trap 'rm -r "${tmp:?}"' EXIT
  path=$(unit_path)
  refused=
  blocked=
  changed=
  for u in $units; do
    render "$u" "$path" >"$tmp/$u"
    w=$(whose "$u")
    case $w in
      missing | ours)
        cmp -s "$tmp/$u" "$dir/$u" || changed="$changed $u"
        continue
        ;;
      foreign) why="was not written by this plugin" ;;
      edited) why="was changed by hand" ;;
      other-root) why="belongs to another Kombinat root" ;;
      elsewhere) why="comes from $(prop "$u" FragmentPath)" ;;
    esac
    blocked="$blocked $u ($w)"
    refused="$refused
$u $why."
    if [ -e "$dir/$u" ]; then
      refused="$refused The change would be:
$(diff -u --label "$dir/$u" --label "written by services" "$dir/$u" "$tmp/$u" || true)"
    fi
  done
  if [ -n "$refused" ]; then
    # On stdout, not in the message: a unit may hold private values, and the log keeps stderr.
    [ -n "$json" ] || printf 'Nothing was changed.\n%s\n\nTo let the plugin take over, move the file out of %s yourself and install again.\nServices that run go on running meanwhile.\n' "$refused" "$dir"
    die 4 "nothing was changed; not this plugin's to change:$blocked"
  fi

  if [ -n "$changed" ]; then
    mkdir -p "$dir"
    for u in $changed; do
      [ ! -e "$dir/$u" ] || cp "$dir/$u" "$tmp/old-$u"
    done
    for u in $changed; do
      # A rename: systemd never sees half a file.
      { cp "$tmp/$u" "$dir/.$u.new" && mv "$dir/.$u.new" "$dir/$u"; } || undo "cannot write $dir/$u"
    done
    systemctl --user daemon-reload >/dev/null 2>&1 || undo "systemctl daemon-reload failed"
  fi
  # shellcheck disable=SC2086 # a list of unit names
  systemctl --user enable $units >/dev/null 2>&1 || undo "systemctl enable failed"

  start=
  for u in $units; do
    if [ "$(prop "$u" ActiveState)" = active ]; then
      case " $changed " in *" $u "*) note "$u runs with its old settings until: kombinat module run services -- restart" ;; esac
      continue
    fi
    pid=$(by_hand "$u")
    if [ -n "$pid" ]; then
      note "$u was not started: process $pid, started by hand, serves this root already. Stop it, then: systemctl --user start $units"
      # The web unit pulls the core's unit in, and two cores must not share one root.
      if [ "$u" = "$core" ]; then break; else continue; fi
    fi
    start="$start $u"
  done
  (PATH=$path && command -v go) >/dev/null 2>&1 || note "Go is not on the services' PATH, and modules written in Go need it: set units.path."
  if [ "$(lingers)" != yes ]; then
    note "The units start when you log in and stop when you log out. To run them from boot on: loginctl enable-linger"
  fi
  if is_wsl; then
    note "WSL stops by itself when no Windows program uses it, whatever services run in it: the desktop-windows plugin holds it."
  fi
  [ -z "$changed" ] || event install "units written:$changed"
  if [ -n "$start" ]; then
    # shellcheck disable=SC2086 # a list of unit names
    systemctl --user start $start >/dev/null 2>&1 || die 6 "installed, but$start did not start: see services logs"
  fi
  if [ -n "$changed" ]; then answer "Installed in $dir:$changed"; else answer "Already installed in $dir: $units"; fi
}

status_it() {
  rc=0
  systemd_answers || { rc=6; note "$why"; }
  rows='[]'
  for u in "$core" "$web"; do
    rows=$(printf '%s' "$rows" | jq -c --arg u "$u" --arg f "$(whose "$u")" --arg a "$(prop "$u" ActiveState)" --arg s "$(prop "$u" SubState)" \
      --arg e "$(prop "$u" UnitFileState)" --arg p "$(prop "$u" MainPID)" --arg h "$(by_hand "$u")" \
      '. + [{unit: $u, file: $f, active: $a, sub: $s, enabled: ($e == "enabled"), pid: ($p | tonumber? // 0), by_hand: ($h | tonumber? // 0)}]')
    if [ -d "$dir/$u.d" ]; then note "$u has your own changes in $dir/$u.d"; fi
  done
  linger=$(lingers)
  if [ "$linger" != yes ]; then note "Lingering is off: the units run only while you are logged in. To change it: loginctl enable-linger"; fi
  if on_windows_disk; then note "$root is on a Windows disk: clone Kombinat into the Linux file system instead."; fi
  if [ -n "$json" ]; then
    jq -nc --argjson u "$rows" --arg r "$root" --arg d "$dir" --arg l "$linger" --arg n "$notes" \
      '{ok: true, data: {root: $r, directory: $d, units: $u, lingering: ($l == "yes"), notes: ($n | split("\n") | map(select(. != "")))}}'
  else
    printf 'root: %s\nunits in: %s\n' "$root" "$dir"
    printf '%s' "$rows" | jq -r '.[] | "\(.unit): file \(.file), \(if .active == "" then "state unknown" else "\(.active) (\(.sub))" end), \(if .enabled then "starts by itself" else "does not start by itself" end)\(if .pid > 0 then ", pid \(.pid)" else "" end)\(if .by_hand > 0 then ", started by hand as pid \(.by_hand)" else "" end)"'
    printf '%s' "$notes"
  fi
  return "$rc"
}

pick() { # pick [core|web]
  case ${1:-} in
    '') picked="$core $web" ;;
    core) picked=$core ;;
    web) picked=$web ;;
    *) die 2 "$1 is not core or web" ;;
  esac
}

logs_it() {
  which='' lines=100
  while [ $# -gt 0 ]; do
    if [ "$1" = --lines ] && [ $# -ge 2 ]; then
      lines=$2
      shift
    elif [ -z "$which" ]; then
      which=$1
    else
      die 2 "logs takes core or web, and --lines N"
    fi
    shift
  done
  pick "$which"
  case $lines in '' | 0* | *[!0-9]* | ?????*) die 2 "--lines takes 1 to 2000" ;; esac
  [ "$lines" -le 2000 ] || die 2 "--lines takes 1 to 2000"
  set -- --user --no-pager --output=short-iso --lines="$lines"
  for u in $picked; do set -- "$@" --unit="$u"; done
  text=$(journalctl "$@" 2>&1) || die 6 "journalctl: $(printf '%s' "$text" | head -c 300)"
  # Journal lines are data: no control characters, and nothing that looks like a credential.
  answer "$(printf '%s\n' "$text" | tr -d '\000-\010\013-\037\177' | sed -E \
    -e 's/(token|password|passwd|secret|api[_-]?key|login)(["'\'']?[=: ]["'\'' ]*)[^[:space:]"'\'',;]{6,}/\1\2***/gI' \
    -e 's/(Bearer|Basic) +[A-Za-z0-9._~+\/=-]{8,}/\1 ***/gI' \
    -e 's/(gh[pousr]_|github_pat_|sk-|xox[abprs]-)[A-Za-z0-9_-]{10,}/\1***/g' \
    -e 's/[0-9a-f]{64,}/***/g')"
}

restart_it() {
  human
  [ $# -le 1 ] || die 2 "restart takes core or web"
  pick "${1:-}"
  need_systemd
  running=
  for u in $picked; do
    if [ "$(prop "$u" ActiveState)" = active ]; then running="$running $u"; fi
  done
  [ -n "$running" ] || die 3 "nothing to restart: $picked not running. To start: systemctl --user start $picked"
  later "systemctl --user try-restart$running" || die 6 "systemd-run failed; run it in a terminal: systemctl --user restart$running"
  event restart "restart:$running"
  answer "Restarting in a second:$running"
}

uninstall_it() {
  human
  need_systemd
  mine=
  for u in "$web" "$core"; do
    w=$(whose "$u")
    case $w in
      missing) continue ;;
      ours) ;;
      edited)
        [ -n "${KOMBINAT_DATA:-}" ] || die 4 "$u was changed by hand and there is no KOMBINAT_DATA to keep a copy in: move it away yourself"
        cp "$dir/$u" "$KOMBINAT_DATA/$u.edited"
        note "$u was changed by hand; a copy is in $KOMBINAT_DATA/$u.edited"
        ;;
      *)
        note "$u stays: it is not this plugin's ($w)."
        continue
        ;;
    esac
    mine="$mine $u"
    if [ -d "$dir/$u.d" ]; then note "Your own changes stay in $dir/$u.d"; fi
  done
  [ -n "$mine" ] || die 3 "nothing to remove: no unit of this plugin for $root in $dir"
  # shellcheck disable=SC2086 # a list of unit names
  systemctl --user disable $mine >/dev/null 2>&1 || die 6 "systemctl disable failed; the unit files are still there"
  for u in $mine; do rm -f "${dir:?}/${u:?}"; done
  event uninstall "units removed:$mine"
  # Still loaded, so the stop works without the files; the reload then forgets them.
  stop="systemctl --user stop$mine; systemctl --user daemon-reload"
  later "$stop" || die 6 "the unit files are gone, but systemd-run failed and the services still run; stop them in a terminal: $stop"
  answer "Removed:$mine. They stop in a second; the data in $root stays."
}

command -v jq >/dev/null 2>&1 || { echo "services: jq is not installed" >&2; exit 5; }
if [ "${1:-}" = --json ]; then json=1; shift; fi
command=${1:-help}
[ $# -eq 0 ] || shift
case $command in
  install | status | uninstall) [ $# -eq 0 ] || die 2 "$command takes no arguments; see help" ;;
  logs | restart) ;;
  help | -h | --help) usage; exit 0 ;;
  *) die 2 "unknown command $command; see help" ;;
esac
check_config
"${command}_it" "$@"
