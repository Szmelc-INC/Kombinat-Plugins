# Shared by the fleet's adapters (sourced, not run). The adapter contract:
# the prompt arrives on stdin, the answer goes to stdout, a non-zero exit
# fails the job. Flags: --access read|full, --model M, --effort E; a value
# must not start with "-" and holds only letters, digits and ._:/@+-.
# shellcheck shell=bash disable=SC2034  # the sourcing adapter reads model and effort
set -euo pipefail
access=read model="" effort=""
usage() {
  printf '%s: %s\n' "${0##*/}" "$*" >&2
  exit 2
}
valid() { [[ $1 =~ ^[A-Za-z0-9][A-Za-z0-9._:/@+-]{0,127}$ ]]; }
parse_flags() {
  while (($#)); do
    case $1 in
      --access | --model | --effort)
        (($# >= 2)) || usage "$1 needs a value"
        valid "$2" || usage "$1 value $2 is refused"
        case $1 in
          --access) access=$2 ;;
          --model) model=$2 ;;
          --effort) effort=$2 ;;
        esac
        shift 2
        ;;
      *) usage "unknown argument $1" ;;
    esac
  done
  [[ $access == read || $access == full ]] || usage "--access must be read or full"
}
need() { command -v "$1" >/dev/null || usage "$1 is not on PATH"; }
