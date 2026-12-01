#!/usr/bin/env bash
# Locales module tests: standalone, then inside the mesh (enabled and disabled).
# Run by `make modules-test` with KOMBINAT_BIN set to the built core; no network.
set -euo pipefail
here=$(cd "$(dirname "$0")/.." && pwd)
bin=${KOMBINAT_BIN:?KOMBINAT_BIN must point at the built kombinat binary}
fail() { printf '✗ locales: %s\n' "$*" >&2; exit 1; }
if ! command -v php >/dev/null 2>&1; then
  [[ -z ${KOMBINAT_REQUIRE_RUNTIMES:-} ]] || fail "php is required (KOMBINAT_REQUIRE_RUNTIMES)"
  printf -- '- locales: skipped, php is missing\n'
  exit 0
fi
root=$(mktemp -d)
trap 'rm -rf "$root"' EXIT
export KOMBINAT_ROOT=$root NO_COLOR=1
unset KOMBINAT_CONFIG KOMBINAT_DATA KOMBINAT_EVENTS
cli() { php -f "$here/src/cli.php" -- "$@"; }
api() { php -f "$here/src/api.php"; }
expect() { # expect CODE CMD...
  local want=$1 rc=0
  shift
  "$@" >/dev/null 2>&1 || rc=$?
  [[ $rc == "$want" ]] || fail "exit $rc, want $want: $*"
}
for f in "$here"/src/*.php; do php -l "$f" >/dev/null || fail "php -l $f"; done

# Standalone: the repo's own packs agree and resolve.
cli check >/dev/null || fail "repo packs: $(cli check)"
[[ $(cli get module.locales.title --locale pl) == Języki ]] || fail "standalone get"

# A fixture with every kind of problem.
p=$root/packs
mkdir -p "$p/good/locales" "$p/bad/locales"
printf '{"module.good.hi":"Hi {name}","module.good.bye":"Bye","module.good.empty":"E"}' >"$p/good/locales/en.json"
printf '{"module.good.hi":"Cześć {name}","module.good.empty":""}' >"$p/good/locales/pl.json"
printf '{"module.bad.a":"A {n}","module.other.b":"B"}' >"$p/bad/locales/en.json"
printf '{"module.bad.a":"A {m}","module.bad.x":"X"}' >"$p/bad/locales/pl.json"
printf '[1]' >"$p/bad/locales/de.json"
export KOMBINAT_CONFIG="{\"packs\":{\"dir\":\"$p\"}}"
[[ $(cli get module.good.hi --locale pl name=Ala) == 'Cześć Ala' ]] || fail "variables"
# shellcheck disable=SC2016 # literal text, never expanded
[[ $(cli get module.good.hi --locale pl 'name={name}$(id)') == 'Cześć {name}$(id)' ]] || fail "a value is never expanded"
[[ $(cli get module.good.hi --locale pl-PL name=x) == 'Cześć x' ]] || fail "region fallback"
[[ $(cli get module.good.bye --locale pl) == Bye ]] || fail "fallback for a missing key"
[[ $(cli get module.good.empty --locale pl) == E ]] || fail "fallback for an empty text"
expect 1 cli get module.good.none
[[ $(cli get module.good.none || true) == module.good.none ]] || fail "a missing key prints itself"
[[ $(cli pack good --locale pl | jq -c '.texts|[.["module.good.hi"],.["module.good.bye"]]') == '["Cześć {name}","Bye"]' ]] || fail "pack"
out=$(cli check --json || true)
got=$(jq -r '.problems[]|"\(.module)/\(.locale) \(.key) \(.problem)"' <<<"$out")
for want in 'good/pl module.good.bye missing key' 'good/pl module.good.empty empty text' \
  'bad/de  not a JSON object' 'bad/en module.other.b key is outside module.bad.*' \
  'bad/pl module.bad.x key is not in en' 'bad/pl module.bad.a placeholders differ from en'; do
  grep -qxF -- "$want" <<<"$got" || fail "check misses: $want in: $got"
done
expect 1 cli check
expect 2 cli pack ../good
expect 2 cli get ../../etc/passwd
expect 2 cli get module.good.hi --locale ../pl
expect 2 cli bogus
expect 2 cli check --bogus
expect 1 cli pack nosuch

# API: the same answers, strict requests.
[[ $(api <<<'{"op":"get","key":"module.good.hi","locale":"pl","vars":{"name":"Ala"}}' | jq -r .data.text) == 'Cześć Ala' ]] || fail "api get"
[[ $(api <<<'{"op":"list"}' | jq '.data|length') == 5 ]] || fail "api list"
for bad in '[]' 'x' '{}' '{"op":"list","x":1}' '{"op":"get"}' '{"op":"get","key":1}' '{"op":"get","key":"module.good.hi","vars":{"a":[]}}'; do
  expect 2 api <<<"$bad"
done

# Drafts through a stub translator: prefixes the text, breaks "Bye", hangs on "E".
stub=$root/stub
# shellcheck disable=SC2016 # the stub expands its own variables
printf '%s\n' '#!/bin/sh' 't=$(cat)' 'case $t in Bye) echo "{lost}";; E) exec sleep 5;; *) echo "$1 $2 $t";; esac' >"$stub"
chmod +x "$stub"
export KOMBINAT_DATA=$root/data
mkdir -p "$KOMBINAT_DATA"
expect 1 cli draft good de # drafts are off by default
export KOMBINAT_CONFIG="{\"packs\":{\"dir\":\"$p\"},\"draft\":{\"command\":[\"$stub\",\"{source}\",\"{target}\"],\"timeout_seconds\":1}}"
before=$(cat "$p"/*/locales/*.json | sha256sum)
out=$(cli draft good de --json || true)
[[ $(jq -c '[.translated,.failed,.pending]' <<<"$out") == '[1,2,0]' ]] || fail "draft counts: $out"
[[ $(jq -r '.["module.good.hi"]' "$KOMBINAT_DATA/drafts/good/de.json") == 'en de Hi {name}' ]] || fail "draft text"
out=$(cli draft good de --json || true)
[[ $(jq -c '[.translated,.failed]' <<<"$out") == '[0,2]' ]] || fail "a draft is reused: $out"
cli draft good pl >/dev/null || true
[[ $(jq -r '.["module.good.hi"]' "$KOMBINAT_DATA/drafts/good/pl.json") == 'Cześć {name}' ]] || fail "existing texts are kept"
[[ $(cat "$p"/*/locales/*.json | sha256sum) == "$before" ]] || fail "a draft wrote into the packs"
expect 2 cli draft good en
expect 2 cli draft ../x de
(
  flock -n 9 || fail "test lock"
  expect 1 cli draft good de
) 9>"$KOMBINAT_DATA/drafts/good/de.lock"
unset KOMBINAT_CONFIG KOMBINAT_DATA

# Mesh: a throwaway root with this module and hello.
mkdir -p "$root/modules" "$root/config"
cp -R "$here" "$root/modules/locales"
cp -R "$here/../hello" "$root/modules/hello"
"$bin" module check >/dev/null 2>&1 || fail "module check"
if "$bin" module run locales -- list >/dev/null 2>&1; then fail "a disabled module must not run"; fi
"$bin" module enable locales >/dev/null 2>&1
[[ $("$bin" module run locales -- get module.hello.title --locale pl) == Hello ]] || fail "mesh get"
"$bin" module run locales -- check >/dev/null || fail "mesh check"
# shellcheck disable=SC2016 # PHP expands its own variables
mirror=$(php -r 'require $argv[1]; echo json_encode(Locales\defaults());' "$here/src/locales.php" | jq -S .)
[[ $("$bin" --json config show | jq -S .modules.locales) == "$mirror" ]] || fail "defaults() and config.default.toml differ"
printf '[lookup]\ndefault = "pl"\n[draft]\ncommand = ["%s", "{source}", "{target}"]\n' "$stub" >"$root/config/locales.local.toml"
[[ $("$bin" module run locales -- get module.locales.title) == Języki ]] || fail "config locale"
"$bin" module run locales -- draft hello de >/dev/null || fail "mesh draft"
[[ -f $root/var/modules/locales/drafts/hello/de.json ]] || fail "mesh draft file"
log=$("$bin" --json log --tail 2)
[[ $(jq -r '[.[].action]|join(",")' <<<"$log") == locales.drafted,core.module.run ]] || fail "events: $log"
"$bin" module disable locales >/dev/null 2>&1
if "$bin" module run locales -- list >/dev/null 2>&1; then fail "a disabled module must not run"; fi
printf '✓ locales: standalone, API, draft and mesh tests passed\n'
