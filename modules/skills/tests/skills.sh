#!/usr/bin/env bash
# Skills tests: made-up modules and directories, standalone and through the core, with broken and hostile skills.
# Run by the repository's check with KOMBINAT_BIN set to the built core.
set -euo pipefail
here=$(cd "$(dirname "$0")/.." && pwd)
bin=${KOMBINAT_BIN:?KOMBINAT_BIN must point at the built kombinat binary}
root=$(mktemp -d)
trap 'rm -rf "$root"' EXIT
export KOMBINAT_ROOT=$root NO_COLOR=1
unset KOMBINAT_ACTOR KOMBINAT_CONFIG KOMBINAT_BUS
fail() { printf '✗ skills: %s\n' "$*" >&2; exit 1; }
expect() {
  local want=$1 rc=0
  shift
  out=$("$@" 2>"$root/.stderr") || rc=$?
  err=$(cat "$root/.stderr")
  [[ $rc == "$want" ]] || fail "$* exited $rc, want $want; stdout: ${out:0:2000}; stderr: $err"
}
is() { [[ $(jq -r "$1" <<<"$out") == "$2" ]] || fail "$1 is $(jq -r "$1" <<<"$out"), want $2"; }

# ---- modules, one of them without a skill, and a directory of skills ----------------------
mkdir -p "$root/modules" "$root/config" "$root/team"
cp -R "$here" "$root/modules/skills"
module() {
  local d=$root/modules/$1
  mkdir -p "$d/src" "$d/locales"
  printf '{"name":"%s","display_name":"T","version":"0.1.0","description":"Test.","depends":[],"provides":{"api":[],"events":[],"capabilities":[],"config":[]},"entrypoints":{"api":false,"cli":false,"ui":false,"worker":false},"locales":["en","pl"]}' "$1" >"$d/module.json"
  printf '# T\n' | tee "$d/MODULE.md" >"$d/ASSERTIONS.md"
  printf -- '---\nname: %s\ndescription: Rings the %s bell.\n---\n' "$1" "$1" >"$d/SKILL.md"
  printf 'enabled = %s\n' "$2" >"$d/config.default.toml"
  printf '{"module.%s.title": "B"}' "$1" | tee "$d/locales/en.json" >"$d/locales/pl.json"
}
module bell true
module gong false
module mute true
rm "$root/modules/mute/SKILL.md"
team=$root/team
skill() { mkdir -p "$team/$1"; cat >"$team/$1/SKILL.md"; }
# No line break at the end, CRLF, markup, control characters: all of it must survive.
printf -- '---\r\nname: exact\r\ndescription: Zażółć "gęślą"\r\n---\r\n<script>alert(1)</script>\033[31m\001 \342\200\250 & end' | skill exact
printf -- '---\nname: exact2\ndescription: d\n---\nends with breaks\n\n\n' | skill exact2
printf -- '---\nname: latin\ndescription: d\n---\nza\277\363\n' | skill latin
printf -- '---\nname: bell\ndescription: Another bell.\n---\n' | skill bell
printf 'no frontmatter\n' | skill plain
printf -- '---\nname: colon\ndescription: Use when: asked\n---\n' | skill colon
: | skill empty
{ printf -- '---\nname: big\ndescription: d\n---\n'; head -c 300000 /dev/zero | tr '\0' x; } | skill big
printf 'private\n' >"$root/private.md"
mkdir -p "$team/filelink" "$team/pipe" "$team/dir/SKILL.md" "$team/noskill" "$root/outside" "$team/two words"
printf -- '---\nname: outside\ndescription: d\n---\n' >"$root/outside/SKILL.md"
cp "$root/outside/SKILL.md" "$team/two words/"
ln -s "$root/private.md" "$team/filelink/SKILL.md"
ln -s "$root/outside" "$team/dirlink"
ln -s "$root/private.md" "$team/README"
mkfifo "$team/pipe/SKILL.md"
sum() { (cd "$root" && find modules team -type f -print0 | sort -z | xargs -0 sha256sum | sha256sum; find modules team | sort | sha256sum); }

# ---- standalone ---------------------------------------------------------------------------
(cd "$here" && CGO_ENABLED=0 go build -o "$root/sk" ./src/cli && CGO_ENABLED=0 go build -o "$root/api" ./src/api)
before=$(sum)
cfg=$(jq -nc --arg d "$team" '{sources:{dirs:["team:" + $d, "again:" + $d, "gone:/nonexistent/skills"]}}')
sa() { (cd "$root/modules/skills" && env KOMBINAT_CONFIG="$cfg" timeout 20 "$@"); }
expect 0 "$root/sk" help
expect 2 sa "$root/sk" nope
expect 2 sa "$root/sk" list --nope
expect 2 sa "$root/api" <<<'nonsense'
for bad in '{"limits":{"skill_bytes":1}}' '{"limits":{"skills":0}}' '{"sources":{"dirs":["/no/name"]}}' '{"sources":{"dirs":["a:relative"]}}' \
  '{"sources":{"dirs":["a:/x/../etc"]}}' '{"sources":{"dirs":["module:/x"]}}' '{"sources":{"dirs":["a:/x","a:/y"]}}'; do
  expect 5 env KOMBINAT_CONFIG="$bad" "$root/sk" list
done
expect 0 sa "$root/sk" --json list
is '[.data.skills[] | select(.source == "module") | .key] | join(" ")' 'module:bell module:gong module:mute module:skills'
is '[.data.skills[] | select(.source == "team") | .folder] | join(" ")' 'bell big colon dir dirlink empty exact exact2 filelink latin pipe plain two words'
is '[.data.skills[] | select(.valid | not) | .folder] | join(" ")' 'mute big dir dirlink empty filelink pipe plain'
is '[.data.skills[] | select(.problems != []) | .folder + "=" + ([.problems[].code] | join("+"))] | join(" ")' \
  'mute=missing big=too_large colon=yaml dir=unreadable dirlink=link empty=frontmatter_missing filelink=link latin=encoding pipe=unreadable plain=frontmatter_missing two words=name_folder'
is '[.data.skills[] | select(.source == "module") | .status] | unique | join(" ")' unknown
is '.data.unknown | contains("modules.call")' true
is '[.data.sources[] | .name + "=" + (.problem // "" | .[0:18])] | join(" ")' 'module= team= again=the same directory gone=no such file or di'
is '.data.skills[] | select(.key == "team:exact") | .description' 'Zażółć "gęślą"'
expect 0 sa "$root/sk" --json list --source team BELL
is '[.data.skills[].key] | join(" ")' 'team:bell'
expect 0 sa "$root/sk" --json list another bell
is '[.data.skills[].key] | join(" ")' 'team:bell'
expect 0 sa "$root/sk" --json list --usable --source team
is '[.data.skills[].folder] | join(" ")' 'bell colon exact exact2 latin two words'
expect 3 sa "$root/sk" list --source nope
expect 0 env KOMBINAT_CONFIG="$cfg" "$root/sk" --json list --source module # not started in the module's directory
is '.data.skills | length' 0

# Byte for byte, printed and through JSON.
for f in exact exact2 latin; do
  sa "$root/sk" read "team:$f" | cmp - "$team/$f/SKILL.md" || fail "read $f changed bytes"
  sa "$root/sk" --json read "$f" >"$root/doc.json"
  jq -j '.data | if .text then .text else (.base64 | halt_error) end' "$root/doc.json" 2>"$root/b64" >"$root/got" || base64 -d "$root/b64" >"$root/got"
  cmp "$root/got" "$team/$f/SKILL.md" || fail "the JSON of $f changed bytes"
  [[ $(jq -r .data.sha256 "$root/doc.json") == "$(sha256sum <"$team/$f/SKILL.md" | cut -d' ' -f1)" ]] || fail "sha256 of $f"
done
# Text whose JSON form would pass the core's output limit goes as base64 and stays below it.
{ printf -- '---\nname: odd\ndescription: d\n---\n'; head -c 200000 /dev/zero | tr '\0' '\001'; } | skill odd
expect 0 sa "$root/sk" --json read team:odd
is '.data | (.text == null) and (.base64 | length > 200000)' true
((${#out} < 1000000)) || fail "the answer is too long"
rm -r "$team/odd"

# A frontmatter of nothing but mistakes, first in its source: bounded, and the skills after it still show.
{ printf -- '---\n'; printf 'junk\n%.0s' {1..40000}; printf 'k%.0s' {1..5000}; printf ': 1\n'; printf 'k%.0s' {1..5000}; printf ': 1\n---\n'; } | skill aaa
expect 0 sa "$root/sk" --json list --source team
is '.data | (.skills | length > 10) and (.skills[0].key == "team:aaa") and (.skills[0].problems | length < 30) and (has("next") | not)' true
((${#out} < 100000)) || fail "the list is too long: ${#out}"
expect 0 sa "$root/sk" --json read team:aaa
is '.data.text | length > 200000' true
((${#out} < 1000000)) || fail "the answer is too long"
rm -r "$team/aaa"

# Nothing outside a source, whatever the key says.
expect 2 sa "$root/sk" read bell
[[ $err == *"module:bell, team:bell"* ]] || fail "ambiguous: $err"
for key in team:.. team:../outside 'team:exact/../../outside' team:/etc 'team:..\outside' team: team:. 'team:a:b'; do expect 2 sa "$root/sk" read "$key"; done
for key in nope:exact team:nope team:noskill team:README ../private.md; do expect 3 sa "$root/sk" read "$key"; done
for key in team:filelink team:dirlink team:pipe team:big team:dir gone:x module:mute; do
  expect 6 sa "$root/sk" read "$key"
  [[ -z $out ]] || fail "$key gave output"
done
expect 0 sa "$root/sk" list
[[ $out != *$'\033'* ]] || fail "a control character reached the terminal"

# Limits: a long list comes in pages, too many skills are cut and said so.
mkdir "$root/many"
words=$(printf 'słowo %.0s' {1..160})
for i in {1000..1599}; do
  mkdir "$root/many/s$i"
  printf -- '---\nname: s%s\ndescription: %s\n---\n' "$i" "$words" >"$root/many/s$i/SKILL.md"
done
cfg=$(jq -nc --arg d "$root/many" '{sources:{modules:false,dirs:["many:" + $d]}}')
from=0 got=0
while :; do
  expect 0 sa "$root/sk" --json list --from "$from"
  ((${#out} < 1000000)) || fail "a page is too long"
  got=$((got + $(jq '.data.skills | length' <<<"$out")))
  from=$(jq '.data.next // 0' <<<"$out")
  ((from > 0)) || break
done
[[ $got == 600 ]] || fail "pages gave $got of 600 skills"
cfg=$(jq -c '.limits.skills = 10' <<<"$cfg")
expect 0 sa "$root/sk" --json list
is '(.data.total | tostring) + " " + (.data.sources[0].problem | contains("limits.skills") | tostring)' '10 true'

# ---- through the core: defaults, module states, and a log without skill text ------------------
diff <("$bin" --json config show skills | jq -S .) <("$root/sk" config | jq -S .) >/dev/null || fail "config.default.toml and src/internal/sk/config.go disagree"
printf '[sources]\ndirs = ["team:%s"]\n' "$team" >"$root/config/skills.toml"
"$bin" module enable skills >/dev/null 2>&1
expect 0 "$bin" module run skills -- --json list --source module
is '[.data.skills[].status] | unique | join(" ")' unknown
printf '[modules]\ngrants = ["skills:modules.call"]\n' >"$root/config/core.toml"
expect 0 "$bin" module run skills -- --json list --source module
is '[.data.skills[] | .folder + "=" + .status] | join(" ")' 'bell=running gong=disabled mute=invalid skills=running'
is '.data | has("unknown")' false
expect 0 "$bin" module run skills -- --json list --usable bell --source module
is '[.data.skills[].key] | join(" ")' module:bell
expect 0 "$bin" module run skills -- --json list --usable gong
is '.data.total' 0
expect 0 "$bin" module run skills -- read module:gong
"$bin" module run skills -- read team:exact2 2>/dev/null | cmp - "$team/exact2/SKILL.md" || fail "the core's output changed bytes"
"$bin" --json log --tail 50 | grep -q 'ends with breaks' && fail "a skill's text reached the log"
[[ $(sum) == "$before" ]] || fail "a source changed"
[[ -z $(find "$root/var" -path '*/skills/*' -type f -not -name '*.db*') ]] || fail "the module wrote data"
printf '✓ skills: standalone, bytes, escapes, limits and mesh tests passed\n'
