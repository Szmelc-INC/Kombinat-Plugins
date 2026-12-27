#!/usr/bin/env bash
# Wiki module tests: standalone (units, packs, exclusions, redaction, parts, notes, reduce, put validation
# and stamping, fresh and stale, check), then inside the mesh (defaults, enabled, events).
# Run by `make modules-test` with KOMBINAT_BIN set to the built core. No network, no model: the agent's
# answers are fixtures.
set -euo pipefail
here=$(cd "$(dirname "$0")/.." && pwd)
bin=${KOMBINAT_BIN:?KOMBINAT_BIN must point at the built kombinat binary}
fail() { printf '✗ wiki: %s\n' "$*" >&2; exit 1; }
if ! command -v php >/dev/null 2>&1; then
  [[ -z ${KOMBINAT_REQUIRE_RUNTIMES:-} ]] || fail "php is required (KOMBINAT_REQUIRE_RUNTIMES)"
  printf -- '- wiki: skipped, php is missing\n'
  exit 0
fi
root=$(mktemp -d)
trap 'rm -rf "$root"' EXIT
export KOMBINAT_ROOT=$root NO_COLOR=1
unset KOMBINAT_EVENTS KOMBINAT_CONFIG KOMBINAT_DATA KOMBINAT_ACTOR
data=$root/data
raw=$root/raw
mkdir -p "$data"

# expect CODE CMD...: run, keep stdout in $out and stderr in $err, check the exit code.
expect() {
  local want=$1 rc=0
  shift
  out=$("$@" 2>"$root/.stderr") || rc=$?
  err=$(cat "$root/.stderr")
  [[ $rc == "$want" ]] || fail "$* exited $rc, want $want; stdout: $out; stderr: $err"
}
cfg() { jq -cn --arg r "$raw/*" '{raw: {units: [$r]}}'; }
w() { KOMBINAT_DATA=$data KOMBINAT_CONFIG=${WCFG:-$(cfg)} php -f "$here/src/cli.php" -- "$@"; }

# Fixtures, built at runtime: secret-shaped values are assembled here, so none sits in the repo.
ghtok="ghp_$(printf 'Zx9Qw7Er%.0s' 1 2 3 4)"
pass="hunter$RANDOM$RANDOM"
small=$raw/small-tool
big=$raw/big
mkdir -p "$small/docs" "$small/secrets" "$small/.hidden" "$small/node_modules" "$big"
printf '# Small tool\nIt frobs widgets.\nexport GH=%s\npassword = %s\n' "$ghtok" "$pass" >"$small/README.md"
printf 'module example.org/small\n\ngo 1.24\n' >"$small/go.mod"
printf 'package main\n\nfunc main() {}\n' >"$small/main.go"
printf '# Design\nThe widget queue is FIFO.\n' >"$small/docs/design.md"
printf 'zebraquux secrets dir\n' >"$small/secrets/a.md"
printf 'zebraquux hidden\n' >"$small/.hidden/b.md"
printf 'zebraquux env\n' >"$small/.env"
printf 'zebraquux token file\n' >"$small/api_token.txt"
printf 'zebraquux dependency\n' >"$small/node_modules/c.md"
printf '\0\1\2zebraquux binary\n' >"$small/blob.txt"
ln -s "$small/secrets/a.md" "$small/link.md"
for i in $(seq -w 1 12); do
  { printf '# Note %s\n' "$i"; for _ in $(seq 1 40); do printf 'Line of note %s about the big unit and its many parts.\n' "$i"; done; } >"$big/n$i.md"
done

# Help, config and the prompt need no data directory.
expect 0 php -f "$here/src/cli.php" -- help
[[ $out == *"pack UNIT"* ]] || fail "help: $out"
expect 0 php -f "$here/src/cli.php" -- prompt
[[ $out == *"## Task ARTICLE"* && $out == *"## Constraints"* ]] || fail "prompt: $out"
prompt_bytes=${#out}

# Units: one per matching directory, both new.
expect 0 w units --json
[[ $(jq -r '[.[] | .unit + ":" + .state] | join(" ")' <<<"$out") == "big:new small-tool:new" ]] || fail "units: $out"
[[ $(jq -r '.[] | select(.unit == "small-tool") | .files' <<<"$out") == 5 ]] || fail "small-tool lists 5 files (blob.txt is dropped only when read): $out"

# A small unit is one ARTICLE pack: reading order, manifests always, exclusions and redaction.
expect 0 w pack small-tool --data-only
pack=$out
[[ $pack == *"task: ARTICLE"* && $pack == *"part: 1/1"* && $pack == *"max_bytes: 12000"* ]] || fail "header: $pack"
[[ $pack != *"## Task ARTICLE"* ]] || fail "--data-only must leave the prompt out"
grep -q -- '--- FILE go.mod' <<<"$pack" || fail "go.mod is a manifest and always read"
order=$(grep -- '--- FILE' <<<"$pack" | awk '{print $3}' | tr '\n' ' ')
[[ $order == "README.md go.mod docs/design.md main.go " ]] || fail "reading order: $order"
for marker in zebraquux "$ghtok" "$pass"; do
  [[ $pack != *"$marker"* ]] || fail "pack leaks $marker"
done
[[ $pack == *"password = [redacted]"* ]] || fail "assignment not redacted: $pack"
expect 0 w pack small-tool
[[ $out == *"## Task ARTICLE"* ]] || fail "pack must start with the prompt"
((${#out} < 12000)) || fail "a small pack must fit the worker's prompt limit: ${#out}"

# Unknown or malformed units.
expect 3 w pack nope
expect 2 w pack ../etc
expect 2 w pack small-tool --part 2

# A big unit is several NOTES parts within the worker's limit, then a reduce pack.
expect 0 w pack big --data-only
[[ $out == *"task: NOTES"* && $out =~ part:\ 1/([0-9]+) ]] || fail "big part 1: $out"
parts=${BASH_REMATCH[1]}
((parts > 1)) || fail "big must need more than one part"
for k in $(seq 1 "$parts"); do
  expect 0 w pack big --part "$k"
  ((${#out} < 12000)) || fail "part $k is ${#out} bytes"
done
expect 2 w pack big --reduce
[[ $err == *"notes missing"* ]] || fail "reduce without notes: $err"
expect 2 w put big --part 1 - <<<"just text"
# The reasoning `ollama run` prints, which names the format too, never becomes the notes.
expect 2 w put big --part 1 - <<<$'Thinking...\nI must print NOTES part 1/9 first.\n...done thinking.\n\nno notes here'
for k in $(seq 1 "$parts"); do
  expect 0 w put big --part "$k" --agent tester - <<<"<think>hm</think>
NOTES part $k/$parts
- note $k fact (n$k.md)
- password = $pass"
done
grep -rq "$pass" "$data/notes" && fail "notes keep a secret"
expect 0 w pack big --reduce
[[ $out == *"task: ARTICLE"* && $out == *"--- NOTES part $parts ---"* && $out == *"note 1 fact"* ]] || fail "reduce: $out"
((${#out} < 12000)) || fail "the reduce pack is ${#out} bytes"
# Notes written before the unit changed are refused until their parts are redone.
sleep 1
printf 'Changed.\n' >>"$big/n01.md"
expect 2 w pack big --reduce
[[ $err == *"before big changed"* ]] || fail "stale notes: $err"
for k in $(seq 1 "$parts"); do
  expect 0 w put big --part "$k" - <<<"NOTES part $k/$parts
- note $k again (n$k.md)"
done
expect 0 w pack big --reduce
[[ $out == *"note 1 again"* ]] || fail "redone notes: $out"

# put: invalid answers are refused with their problems and write nothing.
expect 2 w put small-tool - <<<"no frontmatter at all"
expect 2 w put small-tool - <<<$'---\ntitle: T\n---\n## Overview\nx'
[[ $err == *'"## Key facts" is missing'* && $err == *"summary is missing"* ]] || fail "problems: $err"
[[ ! -e $data/articles/small-tool.md ]] || fail "an invalid article was written"

# put: a fenced answer with chatter, forged stamps and a secret is cleaned, stamped and redacted.
# shellcheck disable=SC2016 # backticks in the fixture are Markdown, not command substitution
article='Sure! Here is the article:
```markdown
---
title: Small tool
kind: project
tags: [Go, Widgets, go]
summary: "A tool that frobs widgets: small."
source: /forged
source_rev: forged
agent: forged
---
## Overview
It frobs widgets (README.md).
## Structure
Unknown.
## Key facts
- token '"$ghtok"' (README.md)
## How to use
`go run .`
## History and decisions
Unknown.
## Open questions
Unknown.
## Sources
README.md
```'
expect 0 w put small-tool --agent local-4b - <<<"$article"
a=$data/articles/small-tool.md
[[ -f $a ]] || fail "article not written"
grep -q "$ghtok" "$a" && fail "article keeps a secret"
grep -q forged "$a" && fail "forged stamps survived"
grep -qx 'unit: small-tool' "$a" || fail "unit stamp: $(cat "$a")"
grep -qx 'agent: "local-4b"' "$a" || fail "agent stamp: $(cat "$a")"
grep -qx 'tags: \["go","widgets"\]' "$a" || fail "tags: $(cat "$a")"
grep -qx 'summary: "A tool that frobs widgets: small."' "$a" || fail "summary: $(cat "$a")"
grep -qx '# Small tool' "$a" || fail "missing title heading: $(cat "$a")"
grep -q '```' "$a" && fail "code fence kept"
expect 0 w check
[[ $out == *"ok   small-tool"* ]] || fail "check: $out"
expect 0 w put big - <<<"${article//$ghtok/x}"
[[ ! -e $data/notes/big ]] || fail "notes stay after the article: $(ls "$data/notes/big")"

# Fresh until the unit changes; stale after.
expect 0 w units --json
[[ $(jq -r '.[] | select(.unit == "small-tool") | .state' <<<"$out") == fresh ]] || fail "not fresh: $out"
sleep 1
printf 'More.\n' >>"$small/docs/design.md"
expect 0 w units --json
[[ $(jq -r '.[] | select(.unit == "small-tool") | .state' <<<"$out") == stale ]] || fail "not stale: $out"

# A broken stored article fails check; status counts and finds orphans.
printf -- '---\ntitle: x\n---\nbroken\n' >"$data/articles/gone.md"
expect 2 w check
[[ $out == *"bad  gone"* ]] || fail "check bad: $out"
expect 0 w status --json
[[ $(jq -c '[.units, .stale, .fresh, .articles, .orphans]' <<<"$out") == '[2,1,1,3,["gone"]]' ]] || fail "status: $out"

# Config is checked.
WCFG='{"pack":{"part_bytes":2000,"tree_bytes":1500}}' expect 2 w units
WCFG='{"redact":{"patterns":["(unclosed"]}}' expect 2 w units
WCFG='{"article":{"dir":"relative/dir"}}' expect 2 w units
unset WCFG
expect 2 env -u KOMBINAT_DATA php -f "$here/src/cli.php" -- status

# ---- mesh: a throwaway root with only this module --------------------------
mkdir -p "$root/modules" "$root/config"
cp -R "$here" "$root/modules/wiki"
expect 0 "$bin" module check
expect 0 "$bin" config show
core_cfg=$(jq -S '.modules.wiki' <<<"$out")
expect 0 php -f "$here/src/cli.php" -- config
[[ $(jq -S . <<<"$out") == "$core_cfg" ]] || fail "defaults differ: core $core_cfg, module $out"
printf '[raw]\nunits = ["%s/*"]\n' "$raw" >"$root/config/wiki.toml"
if "$bin" module run wiki -- units >/dev/null 2>&1; then fail "a disabled module must not run"; fi
expect 0 "$bin" module enable wiki
expect 0 "$bin" module run wiki -- units
[[ $out == *"small-tool"*"stale"* || $out == *"small-tool"*"new"* ]] || fail "mesh units: $out"
expect 0 "$bin" module run --stdin wiki -- put small-tool --agent mesh-agent - <<<"${article//$ghtok/x}"
log=$("$bin" --json log --tail 2)
[[ $(jq -r '[.[].action] | join(",")' <<<"$log") == "wiki.article.written,core.module.run" ]] || fail "log: $log"
[[ $(jq -r '.[0].payload.agent + " " + .[0].subject' <<<"$log") == "mesh-agent unit/small-tool" ]] || fail "event: $log"
[[ $(jq -r '.[0].payload | keys | join(",")' <<<"$log") == "agent,bytes,rev" ]] || fail "event payload: $log"
expect 0 "$bin" module run wiki -- units --json
[[ $(jq -r '.[] | select(.unit == "small-tool") | .state' <<<"$out") == fresh ]] || fail "mesh fresh: $out"
printf -- '- wiki: ok (%d-byte prompt, %d parts for the big unit)\n' "$prompt_bytes" "$parts"
