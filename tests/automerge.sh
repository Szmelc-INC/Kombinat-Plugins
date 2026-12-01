#!/usr/bin/env bash
# Tests of the merge rule (tools/automerge.sh) on made-up facts. No network.
set -euo pipefail
cd "$(dirname "$0")/.."
d=$(mktemp -d)
trap 'rm -rf "$d"' EXIT
n=0
# want RESULT PR_FILTER FILES_FILTER RUN_FILTER: change the good facts and check the decision.
want() {
  jq -n '{user: {id: 95081005, login: "sernik77"}, head: {sha: "abc"}, base: {ref: "main"}, state: "open", draft: false, changed_files: 2}' | jq "$2" >"$d/pr"
  jq -n '[{filename: "modules/new/module.json", status: "added"}, {filename: "modules/new/src/cli.sh", status: "added"}]' | jq "$3" >"$d/files"
  jq -n '{actor: {id: 95081005}, triggering_actor: {id: 95081005}, event: "pull_request", conclusion: "success", path: ".github/workflows/check.yml", head_sha: "abc"}' | jq "$4" >"$d/run"
  printf 'hello\ntasks\n' >"$d/main"
  got=$(bash tools/automerge.sh "$d/pr" "$d/files" "$d/run" "$d/main")
  case $got in "$1"*) ;; *) printf '✗ automerge: want %s, got %s for: %s | %s | %s\n' "$1" "$got" "$2" "$3" "$4" >&2; exit 1 ;; esac
  n=$((n + 1))
}
want merge . . .
want merge '.user.id = 90527981' . '.actor.id = 90527981'
want 'manual: the author' '.user.id = 1' . .
want 'manual: the author' '.user = {id: 1, login: "sernik77"}' . .
want 'manual: the author' '.user = null' . .
want 'manual: the author' '.user.id = "95081005"' . .
want 'manual: the last push' . . '.actor.id = 1'
want 'manual: the last push' . . '.triggering_actor.id = 1'
want 'manual: the last push' . . 'del(.actor)'
want 'manual: the check did' . . '.conclusion = "failure"'
want 'manual: the check did' . . '.event = "push"'
want 'manual: the check did' . . '.path = ".github/workflows/evil.yml"'
want 'manual: the check belongs' . . '.head_sha = "def"'
want 'manual: not an open' '.draft = true' . .
want 'manual: not an open' '.state = "closed"' . .
want 'manual: not an open' '.base.ref = "other"' . .
want 'manual: the file list' '.changed_files = 3' . .
want 'manual: no files' '.changed_files = 0' '[]' .
want 'manual: it changes' . '.[1].status = "modified"' .
want 'manual: it changes' . '.[1].status = "removed"' .
want 'manual: it changes' . '.[1].status = "renamed"' .
want 'manual: it adds' . '.[1].filename = ".github/workflows/x.yml"' .
want 'manual: it adds' . '.[1].filename = "modules/x"' .
want 'manual: it adds' . '.[1].filename = "modules/../x/y"' .
want 'manual: it adds' . '.[1].filename = "README.md"' .
want 'manual: the plugin hello' . '.[1].filename = "modules/hello/extra.md"' .
printf '✓ automerge: %s decisions\n' "$n"
