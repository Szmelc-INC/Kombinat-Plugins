#!/usr/bin/env bash
# Projects tests: standalone, then through the core with made-up projects.
# Run by the repository's check with KOMBINAT_BIN set to a core built in its checkout.
set -euo pipefail
here=$(cd "$(dirname "$0")/.." && pwd)
bin=${KOMBINAT_BIN:?KOMBINAT_BIN must point at the built kombinat binary}
root=$(mktemp -d)
trap 'rm -rf "$root"' EXIT
export KOMBINAT_ROOT=$root NO_COLOR=1
unset KOMBINAT_ACTOR KOMBINAT_CONFIG KOMBINAT_DATA KOMBINAT_EVENTS KOMBINAT_BUS
fail() { printf '✗ projects: %s\n' "$*" >&2; exit 1; }
expect() {
  local want=$1 rc=0
  shift
  out=$("$@" 2>"$root/.stderr") || rc=$?
  err=$(cat "$root/.stderr")
  [[ $rc == "$want" ]] || fail "$* exited $rc, want $want; stdout: $out; stderr: $err"
}
is() { [[ $(jq -r "$1" <<<"$out") == "$2" ]] || fail "$1 is $(jq -r "$1" <<<"$out"), want $2: $out"; }
has() { [[ $out$err == *"$1"* ]] || fail "no \"$1\" in: $out$err"; }

# ---- standalone ------------------------------------------------------------------------
(cd "$here" && CGO_ENABLED=0 go build -o "$root/projects" ./src/cli && CGO_ENABLED=0 go build -o "$root/api" ./src/api)
expect 0 "$root/projects" help
expect 2 "$root/projects" nope
expect 5 "$root/projects" list
expect 5 env KOMBINAT_CONFIG='{"limits":{"projects":0}}' "$root/projects" config
mkdir "$root/data"
expect 2 env KOMBINAT_DATA="$root/data" "$root/api" <<<'nonsense'
expect 0 env KOMBINAT_DATA="$root/data" "$root/api" <<<'{"op":"list"}'
is '.data.projects | length' 0
# only the actors of the config decide
expect 0 env KOMBINAT_DATA="$root/data" KOMBINAT_ACTOR=module:worker "$root/api" <<<'{"op":"set","name":"garden","card":{"title":"Garden","folders":["/srv/garden"]}}'
expect 7 env KOMBINAT_DATA="$root/data" KOMBINAT_ACTOR=module:worker "$root/api" <<<'{"op":"confirm","name":"garden"}'
expect 7 env KOMBINAT_DATA="$root/data" KOMBINAT_ACTOR=module:worker "$root/projects" remove garden
expect 0 env KOMBINAT_DATA="$root/data" KOMBINAT_ACTOR=module:worker "$root/projects" next garden dig a hole
expect 0 env KOMBINAT_DATA="$root/data" KOMBINAT_ACTOR=web "$root/projects" confirm garden
# a damaged file is an error, never "no project"
echo '{' >"$root/data/projects.json"
expect 1 env KOMBINAT_DATA="$root/data" "$root/projects" rules --dir /srv/garden

# ---- through the core ------------------------------------------------------------------
mkdir -p "$root/modules" "$root/config" "$root/work/garden/"{maps/own,src} "$root/work/garden-shed"
ln -s garden/maps/own "$root/work/link"
cp -R "$here" "$root/modules/projects"
diff <("$bin" --json config show projects | jq -S .) <("$root/projects" config | jq -S .) >/dev/null || fail "config.default.toml and src/internal/pj/config.go disagree"
"$bin" module enable projects >/dev/null 2>&1 || fail "enable"
projects() { "$bin" module run projects -- "$@"; }
propose() { "$bin" module run --stdin projects -- --json set "$1"; }
work=$root/work
expect 0 propose garden <<<"{\"title\":\"Garden game\",\"about\":\"A made-up game\",\"folders\":[\"$work/garden\",\"C:\\\\Work\\\\Garden\"],\"exclude\":[\"$work/garden/maps/own\",\"c:/Work/Garden/Hands off\"],\"may\":[\"Work on a copy\"],\"never\":[\"Rebuild\\nrooms\"],\"next\":\"Look at the light\",\"shape\":\"bug\"}"
is '.data.project | [.live == null, .draft.folders[1], .draft.never[0], .next, .title] | map(tostring) | join("|")' 'true|/mnt/c/Work/Garden|Rebuild rooms|Look at the light|Garden game'
stamp=$(jq -r .data.project.stamp <<<"$out")

# a proposal is not in force
expect 0 projects --json rules --dir "$work/garden/maps/own"
is '.data | [.project, .excluded, .text] | map(tostring) | join("|")' '|false|'
expect 0 projects list
has 'waits for the human'
expect 6 projects confirm garden 000000000000
expect 0 projects confirm garden "$stamp"
expect 6 projects confirm garden

expect 0 projects --json match --dir "$work/garden/src"
is '[.data.project, .data.folder] | join("|")' "garden|$work/garden"
expect 0 projects --json match --dir "$work/garden-shed"
is .data.project ''
expect 0 projects --json rules --dir "$work/garden/src/not-there-yet"
is '.data | [.project, .title, .excluded] | map(tostring) | join("|")' 'garden|Garden game|false'
for x in '- Rebuild rooms' "- $work/garden/maps/own" 'C:\\Work\\Garden\\Hands off' '- Work on a copy' 'review -- submit'; do has "$x"; done
[[ $out != *'Look at the light'* ]] || fail "the next step, which any agent writes, is in the rules"
for d in "$work/garden/maps/own" "$work/garden/maps/own/deep" "$work/link" 'C:\WORK\garden\hands OFF\x'; do
  expect 0 projects --json rules --dir "$d"
  is '.data | [.excluded, .excluded_by] | map(tostring) | join("|")' 'true|garden'
done
expect 2 projects rules --dir work/garden
printf '[review]\nhint = false\n' >"$root/config/projects.toml"
expect 0 projects rules --dir "$work/garden"
[[ $out != *review* ]] || fail "the hint is off"

# a closed folder counts for every project, the longest folder wins
expect 0 propose shed <<<"{\"title\":\"Shed\",\"folders\":[\"$work/garden/maps\"]}"
expect 0 projects confirm shed
expect 0 projects --json rules --dir "$work/garden/maps/own"
is '.data | [.project, .excluded, .excluded_by] | map(tostring) | join("|")' 'shed|true|garden'

# a change of one field, rejected; a new project, rejected; removed
expect 0 propose garden <<<'{"never":[]}'
expect 0 projects --json rules --dir "$work/garden"
has 'Rebuild rooms'
expect 0 projects reject garden
expect 0 projects --json show garden
is '[.data.project.draft == null, .data.project.live.never[0]] | map(tostring) | join("|")' 'true|Rebuild rooms'
expect 0 propose third <<<'{"title":"Third","folders":["/srv/third"]}'
expect 0 projects reject third
expect 4 projects show third
expect 0 projects remove shed
expect 0 projects --json list
is '[.data.projects[].name] | join(",")' garden

"$bin" --json log --tail 500 | jq -e '[.[] | select(.action | startswith("projects."))] | ([.[].action] | unique | length == 5) and (tostring | contains("Garden game") or contains("Rebuild") or contains("Look at") | not)' >/dev/null || fail "events: all five, without a word of a card"
[[ -z $(find "$root/var/modules/projects" -type f ! -perm 600) ]] || fail "a kept file is readable by others"
echo "✓ projects"
