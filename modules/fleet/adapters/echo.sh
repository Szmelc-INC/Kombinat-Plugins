#!/usr/bin/env bash
# Test adapter: answers with its prompt. Shows the contract end to end.
here=$(cd "$(dirname "$0")" && pwd)
# shellcheck source=lib.sh
. "$here/lib.sh"
parse_flags "$@"
[[ -z $model && -z $effort ]] || usage "the echo adapter takes no model or effort"
cat
