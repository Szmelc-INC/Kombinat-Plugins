#!/usr/bin/env bash
# Workshop module tests: standalone and inside the mesh, against a local bare repository and a
# stand-in gh that records every call and refuses anything that merges. Nothing reaches the
# network. Run by `make modules-test` with KOMBINAT_BIN set to the built core.
set -euo pipefail
here=$(cd "$(dirname "$0")/.." && pwd)
bin=${KOMBINAT_BIN:?KOMBINAT_BIN must point at the built kombinat binary}
root=$(mktemp -d)
trap 'rm -rf "$root"' EXIT
export KOMBINAT_ROOT=$root NO_COLOR=1
unset KOMBINAT_DATA KOMBINAT_EVENTS KOMBINAT_CONFIG GH_TOKEN GITHUB_TOKEN
export GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1
export GIT_AUTHOR_NAME=t GIT_AUTHOR_EMAIL=t@example.invalid GIT_COMMITTER_NAME=t GIT_COMMITTER_EMAIL=t@example.invalid

fail() { printf '✗ workshop: %s\n' "$*" >&2; exit 1; }

# expect CODE CMD...: run, keep stdout in $out and stderr in $err, check the exit code.
expect() {
  local want=$1 rc=0
  shift
  out=$("$@" 2>"$root/.stderr") || rc=$?
  err=$(cat "$root/.stderr")
  [[ $rc == "$want" ]] || fail "$* exited $rc, want $want; stdout: $out; stderr: $err"
}
has() { [[ $1 == *"$2"* ]] || fail "want \"$2\" in: $1"; }

for f in "$here"/src/*.php; do
  php -l "$f" >/dev/null || fail "php -l $f"
done

# ---- fixtures: a repository with three plugins, a stand-in gh, a root --------
remote=$root/remote.git work=$root/work
git init --quiet --bare --initial-branch=main "$remote"
git init --quiet --initial-branch=main "$work"
# plugin NAME VERSION GREETING: write a plugin made by the workshop's own scaffold.
mkdir -p "$root/sdata"
plugin() {
  mkdir -p "$work/modules/$1"
  # shellcheck disable=SC2016 # PHP variables
  php -r 'namespace Kombinat\Workshop; require $argv[1]."/src/workshop.php"; foreach (scaffold($argv[2], "Plugin $argv[2]", "Does $argv[2] things.", "Wtyczka", "Opis.", "shell") as $p => $f) { $to = "$argv[3]/$p"; @mkdir(dirname($to), 0755, true); file_put_contents($to, str_replace(["\"0.1.0\"", "Hello from"], ["\"$argv[4]\"", $argv[5]], $f["data"])); }' \
    "$here" "$1" "$work/modules/$1" "$2" "$3"
}
publish() { git -C "$work" add -A && git -C "$work" commit --quiet -m "$1" && git -C "$work" push --quiet "$remote" HEAD:main; }
plugin alpha 0.1.0 "Hello from"
plugin beta 0.1.0 "Hello from"
jq '.depends = ["alpha"]' "$work/modules/beta/module.json" >"$root/x" && mv "$root/x" "$work/modules/beta/module.json"
plugin sneaky 0.1.0 "Hello from"
sed -i 's/^enabled = false/enabled = true/' "$work/modules/sneaky/config.default.toml"
plugin linky 0.1.0 "Hello from"
ln -s /etc/hostname "$work/modules/linky/src/link"
publish init

mkdir -p "$root/modules" "$root/config" "$root/fake"
cp -R "$here" "$root/modules/workshop"
cat >"$root/fake/gh" <<EOF
#!/usr/bin/env bash
# Stand-in for the GitHub CLI: answers the calls a contribution makes, from files.
printf '%s\n' "\$*" >>"$root/gh.log"
case "\$*" in *merge*) echo "merge refused" >&2; exit 9 ;; esac
[[ \$1 == api ]] || { [[ "\$1 \$2" == "auth token" ]] && echo stand-in-token && exit 0; exit 8; }
method=\$5 path=\$6
case "\$method \$path" in
  "GET user") echo '{"id": 4242, "login": "tester"}' ;;
  "GET repos/Acme/Plugins") echo '{"permissions": {"push": '"\$(cat "$root/push")"'}}' ;;
  "POST repos/Acme/Plugins/forks") echo '{"full_name": "tester/Plugins"}' ;;
  "GET repos/Acme/Plugins/pulls?"*) cat "$root/pulls.json" ;;
  "POST repos/Acme/Plugins/pulls") cat >"$root/pr.json"; echo '{"number": 7, "html_url": "https://github.com/Acme/Plugins/pull/7"}' ;;
  *) echo "unexpected call" >&2; exit 8 ;;
esac
EOF
chmod +x "$root/fake/gh"
echo true >"$root/push"
echo '[]' >"$root/pulls.json"
cat >"$root/config/workshop.toml" <<EOF
[repo]
slug = "Acme/Plugins"
url = "$remote"
[core]
command = "$bin"
[tools]
gh = "$root/fake/gh"
EOF

# ---- defaults in code and config agree; standalone refuses without data --------
core_cfg=$(KOMBINAT_ROOT=$root/plain bash -c 'mkdir -p "$KOMBINAT_ROOT/modules" && cp -R "$1" "$KOMBINAT_ROOT/modules/workshop" && "$2" --json config show workshop' _ "$here" "$bin")
diff <(jq -S . <<<"$core_cfg") <(php -f "$here/src/cli.php" -- config | jq -S .) >/dev/null || fail "config.default.toml and src/base.php disagree"
expect 5 php -f "$here/src/cli.php" -- list
has "$err" KOMBINAT_DATA
expect 0 php -f "$here/src/cli.php" -- help
has "$out" "never merges"

# ---- mesh ----------------------------------------------------------------------
"$bin" module check >/dev/null 2>&1 || fail "module check"
if "$bin" module run workshop list >/dev/null 2>&1; then fail "a disabled module must not run"; fi
"$bin" module enable workshop >/dev/null 2>&1
run() { "$bin" module run workshop -- "$@"; }
j() { run --json "$@"; }
state() { j list | jq -r --arg n "$1" '.data.plugins[] | select(.name == $n) | .state'; }
# logged ACTION: the newest module event is ACTION, counted by its run, nothing rejected.
logged() {
  local log
  log=$("$bin" --json log --tail 2)
  [[ $(jq -r '.[0].action' <<<"$log") == "$1" ]] || fail "want event $1: $log"
  [[ $(jq -r '.[1].payload.events' <<<"$log") == 1 ]] || fail "run must count one event: $log"
}

expect 0 run list
has "$out" alpha
[[ $(state alpha) == available && $(state workshop) == bundled ]] || fail "states: $out"
[[ $(j search BETA | jq -r '[.data.plugins[].name] | join(",")') == beta ]] || fail "search"
[[ $(j list | jq -r '.data.plugins[] | select(.name == "linky") | .problem') == "src/link is not a plain file" ]] || fail "a link must be reported"
expect 0 run show alpha
has "$out" "Does alpha things."

# install: dependencies first, off by default, no links, no twins
expect 4 run install beta
has "$err" "install first what it depends on: alpha"
expect 0 run install alpha
logged workshop.install
[[ $(state alpha) == installed && -f $root/modules/alpha/.gitignore ]] || fail "alpha must be installed"
[[ $("$bin" --json module ls | jq -r '.[] | select(.name == "alpha") | .status') == disabled ]] || fail "an installed plugin must be off"
"$bin" module enable alpha >/dev/null 2>&1
[[ $("$bin" module run alpha) == "Hello from alpha" ]] || fail "the installed plugin must run"
expect 4 run install alpha
expect 4 run install sneaky
has "$err" "enabled = false"
expect 2 run install linky
expect 3 run install nothing
expect 2 run install ../alpha
[[ ! -e $root/modules/sneaky && ! -e $root/modules/linky ]] || fail "a refused plugin must leave nothing"
expect 0 run install beta
expect 4 run remove alpha
has "$err" "beta depends on alpha"

# what the workshop did not install stays untouched
expect 4 run update workshop
has "$err" "not the workshop's"
expect 4 run remove workshop

# update; hand-made changes are kept unless overwrite says otherwise
expect 4 run update alpha
has "$err" "up to date"
plugin alpha 0.2.0 "Good day from"
publish two
[[ $(state alpha) == installed ]] || fail "no fetch, no news"
expect 0 run refresh
[[ $(state alpha) == update ]] || fail "alpha must have an update"
echo "# by hand" >>"$root/modules/alpha/src/cli.sh"
[[ $(state alpha) == modified ]] || fail "a hand-made change must show"
expect 4 run update alpha
expect 0 run update alpha --overwrite
logged workshop.update
[[ $("$bin" module run alpha) == "Good day from alpha" && $(state alpha) == installed ]] || fail "update"
grep -rq "# by hand" "$root/var/modules/workshop/trash" || fail "the replaced copy must be in the trash"
expect 0 run remove beta
logged workshop.remove
[[ ! -e $root/modules/beta ]] || fail "remove"

# drafts: create, edit, check, apply
expect 0 run create gadget "My gadget" "Does one thing." --title-pl "Gadżet" --description-pl "Robi jedno."
logged workshop.create
expect 4 run create alpha "x" "y"
expect 4 run create gadget "x" "y"
expect 2 run create gizmo "<b>" "y"
expect 0 run check gadget
has "$out" "gadget is valid"
expect 0 run create gadget-php "G" "D." --lang php
expect 0 run check gadget-php
KOMBINAT_BIN=$bin bash "$root/var/modules/workshop/drafts/gadget-php/files/tests/gadget-php.sh" >/dev/null || fail "the php scaffold must pass its own test"
KOMBINAT_BIN=$bin bash "$root/var/modules/workshop/drafts/gadget/files/tests/gadget.sh" >/dev/null || fail "the scaffold must pass its own test"
for bad in ../x /etc/x src/../../x .git/config src/.gitattributes secrets/t a/.env x.pem 'a b' ''; do
  expect 2 run write gadget "$bad" x
done
ln -s "$root" "$root/var/modules/workshop/drafts/gadget/files/out"
expect 2 run write gadget out/x x
expect 2 run check gadget
rm "$root/var/modules/workshop/drafts/gadget/files/out"
id=$(j read gadget module.json | jq -r .data.id)
expect 4 run write gadget module.json '{}' --id 0000
expect 0 run write gadget module.json '{}' --id "$id"
logged workshop.write
expect 4 run check gadget
has "$out" "module.json: missing key"
expect 4 run apply gadget
[[ ! -e $root/modules/gadget ]] || fail "an invalid draft must not be applied"
expect 0 run discard gadget
logged workshop.discard
expect 0 run create gadget "My gadget" "Does one thing."
printf 'if then\n' | "$bin" module run --stdin workshop -- write gadget src/extra.sh - >/dev/null
expect 4 run check gadget
has "$out" "src/extra.sh"
expect 0 run unlink gadget src/extra.sh
expect 0 run apply gadget
logged workshop.apply
[[ $(state gadget) == own ]] || fail "an applied draft is own"
"$bin" module enable gadget >/dev/null 2>&1
[[ $("$bin" module run gadget) == "Hello from gadget" ]] || fail "the applied draft must run"

# contribute: a new plugin, one pull request, never a merge
tok=ghp_$(printf 'a%.0s' {1..36})
expect 0 run write gadget notes.md "token $tok"
expect 4 run contribute gadget
has "$err" "credential"
expect 0 run write gadget notes.md "see $HOME/x"
expect 0 run check gadget
home_depth=${HOME//[^\/]/}
if ((${#home_depth} >= 2)); then has "$out" "home directory"; fi
expect 0 run unlink gadget notes.md
before=$(git -C "$remote" rev-parse main)
expect 0 run contribute gadget --body "Because."
logged workshop.contribute
has "$out" "pull/7"
branch=$(jq -r .head "$root/pr.json")
[[ $branch =~ ^Acme:plugin/gadget-[0-9]{14}$ && $(jq -r .base "$root/pr.json") == main ]] || fail "pull request: $(cat "$root/pr.json")"
branch=${branch#*:}
[[ $(git -C "$remote" rev-parse main) == "$before" ]] || fail "contribute must not move main"
[[ $(git -C "$remote" diff --name-status "main...$branch" | cut -f1 | sort -u) == A ]] || fail "a new plugin only adds files"
[[ $(git -C "$remote" log -1 --format='%an <%ae>' "$branch") == "tester <4242+tester@users.noreply.github.com>" ]] || fail "commit author"
# the same again updates the open pull request
jq -n --arg b "$branch" '[{number: 7, html_url: "https://github.com/Acme/Plugins/pull/7", title: "t", state: "open", merged_at: null, created_at: "", user: {id: 4242}, head: {ref: $b, repo: {full_name: "Acme/Plugins"}}}]' >"$root/pulls.json"
expect 4 run contribute gadget
has "$err" "already has exactly this"
expect 0 run write gadget notes.md "a note"
expect 0 run contribute gadget
has "$out" "Updated pull request #7"
[[ $(git -C "$remote" rev-list --count "main..$branch") == 2 ]] || fail "the open pull request gets one more commit"
expect 0 run contributions
has "$out" "#7"
# a user without push rights sends from a fork
echo false >"$root/push"
echo '[]' >"$root/pulls.json"
sleep 1
expect 0 run contribute gadget
[[ $(jq -r .head "$root/pr.json") == tester:plugin/gadget-* ]] || fail "a fork head: $(cat "$root/pr.json")"

# fork, version rule, stale fork, rebase
expect 0 run fork alpha
logged workshop.fork
expect 4 run contribute alpha
has "$err" "nothing to contribute"
expect 0 run write alpha MODULE.md "$(j read alpha MODULE.md | jq -r .data.content)
More."
expect 4 run contribute alpha
has "$err" "raise version"
expect 0 run diff alpha
has "$out" "+More."
plugin alpha 0.3.0 "Good night from"
publish three
expect 4 run contribute alpha
has "$err" "run rebase first"
expect 0 j rebase alpha
[[ $(jq -r '.data.conflicts | length' <<<"$out") == 0 ]] || fail "rebase: $out"
has "$(j read alpha MODULE.md | jq -r .data.content)" "More."
has "$(j read alpha src/cli.sh | jq -r .data.content)" "Good night"
expect 0 run write alpha module.json "$(j read alpha module.json | jq -r .data.content | sed 's/0\.3\.0/0.4.0/')"
expect 0 run contribute alpha
[[ $(jq -r .title "$root/pr.json") == "feat(alpha): update plugin alpha 0.4.0" ]] || fail "title: $(cat "$root/pr.json")"

# sync: copies of the modules that came with Kombinat (put there by hand, not by the workshop)
plugin gamma 0.1.0 "Hello from"
plugin delta 0.1.0 "Hello from"
plugin eps 0.2.0 "Hello from"
publish shipped
for n in gamma delta eps; do cp -R "$work/modules/$n" "$root/modules/$n"; done
sed -i 's/"0\.1\.0"/"0.2.0"/' "$root/modules/gamma/module.json"
echo "More." >>"$root/modules/gamma/MODULE.md"
echo "More." >>"$root/modules/delta/MODULE.md"
sed -i 's/"0\.2\.0"/"0.1.0"/' "$root/modules/eps/module.json"
expect 0 j sync
[[ $(jq -r '[.data.modules[] | "\(.name)=\(.copy)"] | join(",")' <<<"$out") == delta=differs,eps=ahead,gamma=behind,workshop=missing ]] || fail "sync list: $out"
[[ $(j list | jq -r '.data.plugins[] | select(.name == "gamma") | "\(.state) \(.version) \(.repo_version) \(.copy)"') == "bundled 0.2.0 0.1.0 behind" ]] || fail "a bundled module shows its own version"
expect 0 run list
has "$out" "bundled (copy behind 0.1.0)"
expect 4 run sync delta
has "$err" "raise version"
expect 4 run sync eps
has "$err" "update Kombinat"
expect 3 run sync alpha
expect 0 j fork gamma
[[ $(jq -r '"\(.data.draft.origin) \(.data.draft.version)"' <<<"$out") == "local 0.2.0" ]] || fail "a bundled module forks from here: $out"
expect 4 run sync gamma
has "$err" "already a draft"
expect 0 run discard gamma
echo true >"$root/push"
echo '[]' >"$root/pulls.json"
expect 0 run sync gamma
logged workshop.contribute
has "$out" "pull/7"
[[ $("$bin" --json log --tail 2 | jq -r '.[0].payload | "\(.via) \(.kind)"') == "sync update" ]] || fail "a sync is a contribution via sync"
branch=$(jq -r .head "$root/pr.json")
[[ $branch == Acme:plugin/gamma-* ]] || fail "sync head: $branch"
[[ $(git -C "$remote" show "${branch#*:}:modules/gamma/module.json" | jq -r .version) == 0.2.0 ]] || fail "sync must send the version from here"
[[ ! -e $root/var/modules/workshop/drafts/gamma ]] || fail "sync must leave no draft"
expect 0 run sync workshop
[[ $(jq -r .title "$root/pr.json") == "feat(workshop): add plugin workshop $(jq -r .version "$here/module.json")" ]] || fail "a missing copy is added: $(cat "$root/pr.json")"

# archives: export any module, import it back checked and off, refuse links, twins and bombs
expect 0 j export gamma
logged workshop.export
arch=$(jq -r .data.file <<<"$out")
[[ -f $arch && $(tar -tzf "$arch" | sort | head -1) == gamma/ASSERTIONS.md ]] || fail "export: $out"
expect 2 run import gamma.tar.gz
has "$err" "absolute path"
expect 4 run import "$arch"
has "$err" "already in the modules directory"
mv "$root/modules/gamma" "$root/gamma.shipped"
# only the humans' interfaces import (R38): an agent token, another module or a schedule is refused
mkdir -p "$root/sa"
for who in agent-1 module:tasks core:schedule; do
  expect 7 env KOMBINAT_ACTOR="$who" KOMBINAT_DATA="$root/sa" php -f "$here/src/cli.php" -- import "$arch"
  has "$err" "only cli, web, tui may import"
done
[[ ! -e $root/modules/gamma ]] || fail "a refused import must place nothing"
expect 0 run import "$arch"
logged workshop.import
[[ $(state gamma) == own && -f $root/modules/gamma/.gitignore ]] || fail "an imported module is the workshop's own"
[[ $("$bin" --json module ls | jq -r '.[] | select(.name == "gamma") | .status') == disabled ]] || fail "an imported module must be off"
diff -r -x .gitignore "$root/gamma.shipped" "$root/modules/gamma" >/dev/null || fail "import must give back what was exported"
expect 0 run remove gamma
mkdir -p "$root/evil/m/src" "$root/evil/two/a" "$root/evil/two/b"
ln -s /etc/hostname "$root/evil/m/src/link"
tar -czf "$root/evil/link.tgz" -C "$root/evil" m
expect 2 run import "$root/evil/link.tgz"
has "$err" "links"
touch "$root/evil/two/a/x" "$root/evil/two/b/x"
tar -czf "$root/evil/two.tgz" -C "$root/evil/two" a b
expect 2 run import "$root/evil/two.tgz"
has "$err" "one module directory"
head -c 20000000 /dev/zero | gzip >"$root/evil/bomb.tgz"
expect 2 run import "$root/evil/bomb.tgz"
has "$err" "limits"
cp -R "$root/gamma.shipped" "$root/evil/gamma"
sed -i 's/^enabled = false/enabled = true/' "$root/evil/gamma/config.default.toml"
tar -czf "$root/evil/on.tgz" -C "$root/evil" gamma
expect 4 run import "$root/evil/on.tgz"
has "$err" "enabled = false"
[[ ! -e $root/modules/gamma && ! -e $root/modules/m && ! -e $root/modules/a ]] || fail "a refused archive must leave nothing"

# the api entrypoint answers the same documents
api() { printf '%s' "$1" | "$bin" module run --stdin --entrypoint api workshop; }
[[ $(api '{"op":"drafts"}' | jq -r '[.data.drafts[].name] | join(",")') == alpha,gadget,gadget-php ]] || fail "api drafts"
expect 2 api '{"op":"merge","name":"alpha"}'
expect 2 api '{"op":"install","name":"alpha","x":1}'
expect 2 api '{"op":"install","name":["alpha"]}'
expect 2 api 'nonsense'

# no merge anywhere: not in the calls made, not in the code
if grep -qi merge "$root/gh.log"; then fail "the workshop asked GitHub to merge"; fi
if grep -nE "pulls/[^'\"]*/merge|pr', *'merge|enablePullRequestAutoMerge|/merges" "$here"/src/*.php; then fail "the code can merge"; fi
[[ ! -e $root/var/modules/workshop/stage || -z $(ls -A "$root/var/modules/workshop/stage") ]] || fail "stage must be empty"
printf '✓ workshop: standalone and mesh tests passed\n'
