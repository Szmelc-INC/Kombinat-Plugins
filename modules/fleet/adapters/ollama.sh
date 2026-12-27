#!/usr/bin/env bash
# A local Ollama model. It has no tools, so it is read access only; effort
# is its thinking level (true, false, low, medium or high).
here=$(cd "$(dirname "$0")" && pwd)
# shellcheck source=lib.sh
. "$here/lib.sh"
parse_flags "$@"
[[ $access == read ]] || usage "an ollama model has no tools: access must be read"
[[ -n $model ]] || usage "--model is required"
need ollama
args=(run --nowordwrap --hidethinking)
if [[ -n $effort ]]; then
  case $effort in true | false | low | medium | high) args+=("--think=$effort") ;; *) usage "--effort must be true, false, low, medium or high" ;; esac
fi
exec ollama "${args[@]}" "$model"
