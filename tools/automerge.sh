#!/usr/bin/env bash
# The merge rule, as one decision over facts: prints "merge", or "manual: WHY".
# shellcheck disable=SC2016 # jq programs, not shell
#   automerge.sh PR.json FILES.json RUN.json MAIN_NAMES
# PR.json: the pull request from the GitHub API. FILES.json: its files, one array. RUN.json: the
# workflow run of the check. MAIN_NAMES: a file with the plugin names on main, one per line.
# It reads data only; it never sees or runs a file of the pull request.
set -euo pipefail
pr=$1 files=$2 run=$3 main=$4
# sernik77 and hajtuszko, by account id: a login can be renamed and taken over, an id cannot.
trusted='[95081005, 90527981]'
no() { printf 'manual: %s\n' "$1"; exit 0; }
is() { [[ $(jq -r "$1" "$2" --argjson t "$trusted") == true ]]; }

is '(.user.id | type) == "number" and (.user.id as $u | $t | index($u) != null)' "$pr" || no 'the author is not a maintainer of plugins'
is '(.actor.id as $a | $t | index($a) != null) and (.triggering_actor.id as $a | $t | index($a) != null)' "$run" || no 'the last push or run was started by someone else'
is '.event == "pull_request" and .conclusion == "success" and .path == ".github/workflows/check.yml"' "$run" || no 'the check did not pass'
[[ $(jq -r .head.sha "$pr") == "$(jq -r .head_sha "$run")" ]] || no 'the check belongs to another commit'
is '.state == "open" and .draft == false and .base.ref == "main"' "$pr" || no 'not an open, ready pull request to main'
[[ $(jq -r .changed_files "$pr") == "$(jq length "$files")" ]] || no 'the file list is incomplete'
is 'length > 0 and length <= 300' "$files" || no 'no files, or too many of them'
is 'all(.[]; .status == "added")' "$files" || no 'it changes, removes or renames existing files'
is 'all(.[]; .filename | test("^modules/[a-z][a-z0-9]*(-[a-z0-9]+)*/[A-Za-z0-9_./-]+$"))' "$files" || no 'it adds files outside modules/NAME/'
while IFS= read -r name; do
  if grep -qxF -- "$name" "$main"; then no "the plugin $name already exists"; fi
done < <(jq -r '[.[].filename | split("/")[1]] | unique[]' "$files")
echo merge
