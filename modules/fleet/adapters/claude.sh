#!/usr/bin/env bash
# Claude Code in print mode. read: no tools, no MCP servers, no saved
# session. full: every permission skipped (the agent is tier exec).
here=$(cd "$(dirname "$0")" && pwd)
# shellcheck source=lib.sh
. "$here/lib.sh"
parse_flags "$@"
need claude
args=(-p --no-session-persistence)
if [[ $access == full ]]; then
  args+=(--dangerously-skip-permissions)
else
  args+=(--tools "" --strict-mcp-config)
fi
[[ -z $model ]] || args+=(--model "$model")
[[ -z $effort ]] || args+=(--effort "$effort")
exec claude "${args[@]}"
