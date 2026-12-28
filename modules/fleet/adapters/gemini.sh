#!/usr/bin/env bash
# Gemini CLI headless. read: plan mode (read-only). full: every tool
# approved (the agent is tier exec). The answer is the JSON's response.
here=$(cd "$(dirname "$0")" && pwd)
# shellcheck source=lib.sh
. "$here/lib.sh"
parse_flags "$@"
[[ -z $effort ]] || usage "the gemini adapter takes no effort"
need gemini
need jq
mode=plan
[[ $access == read ]] || mode=yolo
args=(-p "" -o json --approval-mode "$mode")
[[ -z $model ]] || args+=(-m "$model")
gemini "${args[@]}" | jq -er '.response // empty'
