#!/usr/bin/env bash
# Tests of desktop-windows: the program's logic, and the CLI against a made-up Windows.
# Run by the repository's check with KOMBINAT_BIN set to the built core. The windows need a real Windows.
set -euo pipefail
here=$(cd "$(dirname "$0")/.." && pwd)
bin=${KOMBINAT_BIN:?KOMBINAT_BIN must point at the built kombinat binary}
root=$(mktemp -d)
trap 'rm -rf "$root"' EXIT
export KOMBINAT_ROOT=$root NO_COLOR=1 PYTHONDONTWRITEBYTECODE=1
unset KOMBINAT_ACTOR KOMBINAT_CONFIG
fail() { printf '✗ desktop-windows: %s\n' "$*" >&2; exit 1; }

python3 -c 'import ast, sys
for f in sys.argv[1:]: ast.parse(open(f, encoding="utf-8").read(), f)' "$here"/windows/Kombinat.pyw "$here"/windows/kombinat_desktop/*.py
python3 "$here/tests/core_test.py" 2>"$root/py.log" || fail "$(cat "$root/py.log")"
LC_ALL=C grep -nP '[^\x00-\x7F]' "$here/windows/install.ps1" && fail "Windows PowerShell reads install.ps1 as ANSI: ASCII only"

# The shell line that runs in WSL answers the token and both addresses, on three lines.
read_wsl=$(python3 -c 'import sys; sys.path.insert(0, sys.argv[1]); from kombinat_desktop import core; print(core.READ_WSL)' "$here/windows")
mkdir -p "$root/home/k/secrets" "$root/home/k/var/run" "$root/home/k/var/modules/interfaces-web"
echo tok-api >"$root/home/k/secrets/api_token"
printf '{\n  "port": 2138\n}\n' >"$root/home/k/var/run/api.json"
echo '{"url":"http://127.0.0.1:2140"}' >"$root/home/k/var/modules/interfaces-web/ui.json"
want=$'tok-api\n{  "port": 2138}\n{"url":"http://127.0.0.1:2140"}'
# shellcheck disable=SC2088 # the tilde is data here
for dir in "$root/home/k" '~/k'; do
  [[ $(HOME=$root/home bash -c "$read_wsl" kombinat "$dir") == "$want" ]] || fail "the reader in WSL: $dir"
done
echo tok-desktop >"$root/home/k/secrets/token-desktop"
[[ $(bash -c "$read_wsl" kombinat "$root/home/k" | head -n 1) == tok-desktop ]] || fail "the program's own token comes first"

# ---- the CLI through the core ----------------------------------------------------------
mkdir -p "$root/modules" "$root/config" "$root/win" "$root/bin"
cp -R "$here" "$root/modules/desktop-windows"
cat >"$root/bin/powershell" <<SH
#!/bin/sh
printf '%s\n' "\$*" >>"$root/ps.log"
case \$* in
  *LocalApplicationData*) printf '%s\r\n' "$root/win" ;;
  *Remove-Item*) rm -rf "$root/win/KombinatDesktop" ;;
esac
SH
cat >"$root/bin/wslpath" <<'SH'
#!/bin/sh
if [ "$1" = -w ]; then printf '%s\n' '\\wsl.localhost\Test-1\'; else printf '%s\n' "$2"; fi
SH
chmod +x "$root/bin/"*
export PATH=$root/bin:$PATH
printf '[windows]\npowershell = "%s"\n' "$root/bin/powershell" >"$root/config/desktop-windows.toml"
"$bin" module check >/dev/null 2>&1 || fail "$("$bin" module check 2>&1)"
"$bin" module enable desktop-windows >/dev/null 2>&1
run() { "$bin" module run desktop-windows -- "$@"; }
code() { local rc=0; run "$@" >/dev/null 2>&1 || rc=$?; echo "$rc"; }
app=$root/win/KombinatDesktop
[[ $(code help) == 0 && $(code nope) == 2 && $(code status) == 3 && $(code uninstall) == 3 ]] || fail "exit codes"
run install >/dev/null
diff -r "$here/windows" "$app" | grep -v '^Only in .*: settings.json$' && fail "the copy differs"
[[ $(jq -r '.distro + " " + .root' "$app/settings.json") == "Test-1 $root" ]] || fail "settings: $(cat "$app/settings.json")"
grep -qF "'$root/win\\KombinatDesktop\\install.ps1'" "$root/ps.log" || fail "the setup was not started: $(cat "$root/ps.log")"
[[ $(run --json status | jq -r .data.ready) == false ]] || fail "not ready before the setup ran"
printf 'x\r\nready\r\n' >"$app/install.log"
[[ $(run --json status | jq -r .data.ready) == true ]] || fail "ready"
jq '.widget = {"visible": true}' "$app/settings.json" >"$root/s" && cp "$root/s" "$app/settings.json"
run install >/dev/null
[[ $(jq -r .widget.visible "$app/settings.json") == true ]] || fail "an update must keep the settings"
rc=0
(cd "$here" && KOMBINAT_ACTOR=module:other KOMBINAT_CFG_WINDOWS_POWERSHELL=$root/bin/powershell sh src/cli.sh uninstall) >/dev/null 2>&1 || rc=$?
[[ $rc == 7 && -d $app ]] || fail "only the human uninstalls (exit $rc)"
run uninstall >/dev/null
[[ ! -e $app ]] || fail "uninstall"
[[ $("$bin" --json log --action desktop-windows --tail 9 | jq -r '[.[].action] | join(" ")') == "desktop-windows.install desktop-windows.install desktop-windows.uninstall" ]] || fail "events"
printf '[windows]\npowershell = "/nonexistent"\n' >"$root/config/desktop-windows.toml"
[[ $(code install) == 6 ]] || fail "without Windows"
printf '✓ desktop-windows: logic, reader, CLI and gate tests passed\n'
