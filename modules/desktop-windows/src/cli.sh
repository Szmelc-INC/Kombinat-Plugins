#!/bin/sh
# desktop-windows CLI: puts the Windows program of Kombinat on the Windows side of this WSL machine.
# Inside the mesh the core sets KOMBINAT_CFG_*, KOMBINAT_ACTOR and KOMBINAT_EVENTS and starts it in the module's
# directory. Standalone: sh modules/desktop-windows/src/cli.sh COMMAND
# shellcheck disable=SC2016 # single quotes hold jq programs with their own variables
set -eu

module=$(cd "$(dirname "$0")/.." && pwd)
root=$(cd "$module/../.." && pwd)
powershell=${KOMBINAT_CFG_WINDOWS_POWERSHELL:-/mnt/c/Windows/System32/WindowsPowerShell/v1.0/powershell.exe}
json=

usage() {
  cat <<'EOF'
Usage: desktop-windows [--json] COMMAND
  install     copy the program to Windows and set it up in a window of its own (human only)
  status      where it is, whether it is set up, and the end of its log
  uninstall   remove the program, its settings and its shortcuts from Windows (human only)
  help        print this help
Exit codes: 0 done, 1 failed, 2 usage, 3 not installed, 6 no Windows here, 7 for the human only.
EOF
}

die() { # die CODE MESSAGE
  if [ -n "$json" ]; then
    jq -nc --arg m "$2" --argjson c "$1" '{ok: false, error: {code: $c, message: $m}}'
  else
    printf 'desktop-windows: %s\n' "$2" >&2
  fi
  exit "$1"
}

answer() { # answer TEXT JQ-ARGS...: the last argument is the data as a jq program
  text=$1
  shift
  if [ -n "$json" ]; then jq -nc "$@" | jq -c '{ok: true, data: .}'; else printf '%s\n' "$text"; fi
}

event() { # event ACTION SUMMARY
  [ -z "${KOMBINAT_EVENTS:-}" ] || jq -nc --arg a "desktop-windows.$1" --arg s "$2" '{action: $a, summary: $s}' >>"$KOMBINAT_EVENTS"
}

human() { # only the core sets KOMBINAT_ACTOR, so a run by hand counts as the human
  [ -n "${KOMBINAT_ACTOR:-}" ] || return 0
  printf '%s' "${KOMBINAT_CONFIG:-"{}"}" | jq -e --arg a "$KOMBINAT_ACTOR" \
    '(.gates.human_actors // ["cli", "web", "tui"]) | index($a) != null' >/dev/null || die 7 "only the human changes Windows"
}

# ps SCRIPT: runs it in Windows PowerShell and prints its output as UTF-8 without carriage returns.
ps() {
  (cd /mnt/c 2>/dev/null || cd /; "$powershell" -NoProfile -NonInteractive -Command "[Console]::OutputEncoding=[Text.Encoding]::UTF8; $1" </dev/null) | tr -d '\r'
}

locate() {
  if [ ! -x "$powershell" ] || ! command -v wslpath >/dev/null 2>&1; then
    die 6 "no Windows PowerShell here: this module is for Kombinat in WSL"
  fi
  appdata=$(ps "[Environment]::GetFolderPath('LocalApplicationData')") || appdata=
  [ -n "$appdata" ] || die 6 "Windows does not answer"
  # The path goes into PowerShell strings, where all of these end one.
  case $appdata in *"'"* | *"‘"* | *"’"* | *"‚"* | *"‛"*) die 6 "a quote in the Windows profile path is not supported" ;; esac
  target_win="$appdata\\KombinatDesktop"
  target=$(wslpath -u "$appdata")/KombinatDesktop
}

install_it() {
  human
  locate
  distro=$(wslpath -w / | awk -F '[\\\\]' '{print $4}')
  [ -n "$distro" ] || die 6 "cannot tell the name of this WSL distribution"
  mkdir -p "$target/kombinat_desktop"
  cp "$module/windows/Kombinat.pyw" "$module/windows/install.ps1" "$module/windows/requirements.txt" "$target/"
  cp "$module"/windows/kombinat_desktop/* "$target/kombinat_desktop/"
  # What the human changed stays; only where Kombinat lies is written anew.
  old=$(jq -c 'objects' "$target/settings.json" 2>/dev/null) || old=
  printf '%s' "${old:-"{}"}" | jq --arg d "$distro" --arg r "$root" '. + {distro: $d, root: $r}' >"$target/settings.json.new"
  mv "$target/settings.json.new" "$target/settings.json"
  rm -f "$target/install.log"
  ps "Start-Process powershell.exe -ArgumentList ('-NoProfile -ExecutionPolicy Bypass -File \"' + '$target_win\\install.ps1' + '\"')" ||
    die 1 "Windows did not start the setup"
  event install "Kombinat for Windows copied, setup started"
  answer "Copied to $target_win. A setup window opens on Windows; when it closes, Kombinat starts and is in the Start Menu." \
    --arg d "$target_win" '{directory: $d}'
}

status_it() {
  locate
  [ -f "$target/kombinat_desktop/app.py" ] || die 3 "not installed: run install"
  setup=$(tail -n 1 "$target/install.log" 2>/dev/null | tr -d '\r') || setup=
  tail=$(tail -n 5 "$target/desktop.log" 2>/dev/null) || tail=
  answer "$(printf 'directory: %s\nsetup: %s\n%s' "$target_win" "${setup:-not finished}" "$tail")" \
    --arg d "$target_win" --arg s "$setup" --arg l "$tail" '{directory: $d, ready: ($s == "ready"), setup: $s, log: $l}'
}

uninstall_it() {
  human
  locate
  [ -f "$target/kombinat_desktop/app.py" ] || die 3 "not installed"
  dir="'$target_win'"
  # Only the program's own processes and the shortcuts that point into its directory.
  ps "\$d = $dir; Get-CimInstance Win32_Process -Filter \"Name='pythonw.exe'\" | Where-Object { \$_.CommandLine -and \$_.CommandLine.Contains(\$d) } | ForEach-Object { Stop-Process -Id \$_.ProcessId -Force -ErrorAction SilentlyContinue }
\$s = New-Object -ComObject WScript.Shell
foreach (\$f in 'Programs', 'Startup') { \$l = Join-Path ([Environment]::GetFolderPath(\$f)) 'Kombinat.lnk'; if ((Test-Path -LiteralPath \$l) -and \$s.CreateShortcut(\$l).Arguments.Contains(\$d)) { Remove-Item -LiteralPath \$l } }
Start-Sleep -Milliseconds 800
Remove-Item -LiteralPath \$d -Recurse -Force" || die 1 "Windows could not remove everything in $target_win"
  event uninstall "Kombinat for Windows removed"
  answer "Removed $target_win and its shortcuts." --arg d "$target_win" '{directory: $d}'
}

if [ "${1:-}" = --json ]; then json=1; shift; fi
command=${1:-help}
[ $# -le 1 ] || die 2 "$command takes no arguments; see help"
case $command in
  install) install_it ;;
  status) status_it ;;
  uninstall) uninstall_it ;;
  help | -h | --help) usage ;;
  *) die 2 "unknown command $command; see help" ;;
esac
