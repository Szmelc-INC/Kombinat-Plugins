#!/usr/bin/env bash
# Codex non-interactive. read: read-only sandbox. full: no sandbox and no
# approvals (the agent is tier exec). Only the last message is the answer.
here=$(cd "$(dirname "$0")" && pwd)
# shellcheck source=lib.sh
. "$here/lib.sh"
parse_flags "$@"
need codex
last=$(mktemp)
trap 'rm -f "$last"' EXIT
args=(exec --skip-git-repo-check --ephemeral -o "$last")
if [[ $access == full ]]; then
  args+=(--dangerously-bypass-approvals-and-sandbox)
else
  args+=(-s read-only)
fi
[[ -z $model ]] || args+=(-m "$model")
[[ -z $effort ]] || args+=(-c "model_reasoning_effort=$effort")
codex "${args[@]}" - >&2
cat "$last"
