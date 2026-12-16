#!/usr/bin/env bash
# One update of the checkout, run as a unit of its own (src/control.php, op_update):
#   update.sh ROOT DATA REMOTE BRANCH GIT SYSTEMCTL UNIT...
# The new version is built and checked beside the checkout first. Only then is the checkout
# fast-forwarded, the programs are swapped and the units restarted, so a version that does not
# build or validate changes nothing. Progress goes to DATA/update.json and DATA/update.log.
set -euo pipefail
root=$1 data=$2 remote=$3 branch=$4 git=$5 systemctl=$6
shift 6
units=("$@")
exec >>"$data/update.log" 2>&1
unset KOMBINAT_ROOT KOMBINAT_DATA KOMBINAT_CONFIG KOMBINAT_EVENTS
export GIT_TERMINAL_PROMPT=0 CGO_ENABLED=0 GOFLAGS=-buildvcs=false NO_COLOR=1
build=$data/build
from='' to='' step=start

state() { # state STATE: hashes and steps hold no character JSON would need escaped
  printf '{"state":"%s","step":"%s","from":"%s","to":"%s","at":"%s"}\n' "$1" "$step" "$from" "$to" "$(date -u +%Y-%m-%dT%H:%M:%SZ)" >"$data/update.json.tmp"
  mv "$data/update.json.tmp" "$data/update.json"
}
begin() {
  step=$1
  printf '==> %s\n' "$step"
  state running
}
finish() {
  local rc=$?
  rm -rf "$build"
  if [[ $rc != 0 ]]; then
    printf '✗ failed at: %s\n' "$step"
    state failed
  fi
}
trap finish EXIT

begin fetch
"$git" -C "$root" fetch --quiet --no-tags "$remote" "+refs/heads/$branch:refs/remotes/$remote/$branch"
from=$("$git" -C "$root" rev-parse --short HEAD)
commit=$("$git" -C "$root" rev-parse "refs/remotes/$remote/$branch")
to=${commit:0:${#from}}
[[ $("$git" -C "$root" rev-parse --abbrev-ref HEAD) == "$branch" ]] || { echo "the checkout is not on $branch"; exit 1; }
[[ -z $("$git" -C "$root" status --porcelain --untracked-files=no) ]] || { echo "the checkout has changed files"; exit 1; }
"$git" -C "$root" merge-base --is-ancestor HEAD "$commit" || { echo "the checkout has own commits"; exit 1; }

begin build
rm -rf "$build"
mkdir -p "$build/src" "$build/bin"
"$git" -C "$root" archive "$commit" | tar -x -C "$build/src"
(cd "$build/src" && go build -trimpath -o "$build/bin/kombinat" ./core/cmd/kombinat)
# Programs of modules that are in bin/ already: modules/NAME/src/ui is one Go program.
for dir in "$build"/src/modules/*/src/ui; do
  name=${dir%/src/ui}
  name=${name##*/}
  if [[ -f $dir/main.go && -x $root/bin/$name ]]; then
    printf '  %s\n' "$name"
    (cd "$build/src/modules/$name" && go build -trimpath -o "$build/bin/$name" ./src/ui)
  fi
done

begin check
KOMBINAT_ROOT=$build/src "$build/bin/kombinat" module check

begin merge
"$git" -C "$root" merge --quiet --ff-only "$commit"

begin install
mkdir -p "$root/bin"
for f in "$build"/bin/*; do
  name=${f##*/}
  # A rename: the running program keeps its old file.
  cp "$f" "$root/bin/.$name.new"
  mv "$root/bin/.$name.new" "$root/bin/$name"
done

begin restart
active=()
for u in "${units[@]}"; do
  if "$systemctl" --user is-active --quiet "$u"; then active+=("$u"); fi
done
if ((${#active[@]} > 0)); then "$systemctl" --user restart "${active[@]}"; fi
step='done'
state 'done'
printf '✓ %s -> %s\n' "$from" "$to"
