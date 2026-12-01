#!/usr/bin/env bash
# The whole check of this repository; CI runs exactly this. KOMBINAT_BIN is a built Kombinat core.
#   KOMBINAT_BIN=/path/to/kombinat bash tools/check.sh [PLUGIN...]
# Without names every plugin is tested; the structure checks always cover all of them.
set -euo pipefail
cd "$(dirname "$0")/.."
bin=${KOMBINAT_BIN:?KOMBINAT_BIN must point at the built kombinat binary}
export NO_COLOR=1
bad=0
no() { printf '✗ %s\n' "$*" >&2; bad=1; }

# 1. Structure: plain files with plain names, one kebab-case directory per plugin.
while IFS= read -r -d '' line; do
  mode=${line%% *} path=${line#*$'\t'}
  [[ $path == modules/* ]] || continue
  [[ $mode == 100644 || $mode == 100755 ]] || no "$path: links and submodules are not allowed"
  [[ $path =~ ^modules/[a-z][a-z0-9]*(-[a-z0-9]+)*/[A-Za-z0-9_./-]+$ ]] || no "$path: letters, digits, dot, underscore, hyphen only, inside modules/NAME/"
  case "/${path,,}" in
    */.git/* | */.gitignore | */.gitattributes | */.gitmodules | */secrets/* | */.env* | *.pem | *.key | *.p12 | *.pfx | *.kdbx | *.db | *.sqlite | *.local.toml | *.local.json | */.netrc | */.npmrc)
      no "$path: git metadata, secrets, databases and personal overrides are not allowed" ;;
  esac
  size=$(git cat-file -s "${line:7:40}")
  ((size <= 262144)) || no "$path: larger than 256 KiB"
done < <(git ls-files -s -z)

# 2. Nothing that looks like a credential.
if git grep -nIE 'gh[pousr]_[A-Za-z0-9]{30,}|github_pat_[A-Za-z0-9_]{30,}|AKIA[0-9A-Z]{16}|xox[abprs]-[A-Za-z0-9-]{20,}|-----BEGIN [A-Z ]*PRIVATE KEY-----' -- modules; then
  no "credential-shaped text"
fi

# 3. The core validates every plugin, and every plugin is off by default and has a test.
KOMBINAT_ROOT=$PWD "$bin" module check || bad=1
for d in modules/*/; do
  name=$(basename "$d")
  [[ $(KOMBINAT_ROOT=$PWD "$bin" --json config show "$name" | jq -r .enabled) == false ]] || no "$name: config.default.toml must say enabled = false"
  compgen -G "$d/tests/*.sh" >/dev/null || no "$name: tests/ needs at least one .sh test"
done
((bad == 0)) || exit 1

# 4. Sources parse.
shopt -s nullglob
out=$(gofmt -l modules) && [[ -z $out ]] || { no "gofmt: $out"; exit 1; }
shellcheck tools/*.sh tests/*.sh modules/*/src/*.sh modules/*/tests/*.sh
while IFS= read -r -d '' f; do php -l "$f" >/dev/null || no "$f"; done < <(git ls-files -z -- 'modules/*.php')
((bad == 0)) || exit 1

# 5. Tests.
bash tests/automerge.sh
names=("$@")
((${#names[@]})) || for d in modules/*/; do names+=("$(basename "$d")"); done
for name in "${names[@]}"; do
  for t in "modules/$name"/tests/*.sh; do
    printf '==> %s\n' "$t"
    KOMBINAT_BIN=$bin bash "$t"
  done
  if [[ -f modules/$name/go.mod ]]; then
    printf '==> go vet and go test: %s\n' "$name"
    (cd "modules/$name" && CGO_ENABLED=0 go vet ./... && CGO_ENABLED=0 go test ./...)
  fi
done
printf '✓ all plugins pass\n'
