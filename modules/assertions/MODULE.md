# Assertions
> Checks a statement about this computer with plain code instead of an agent's word, and answers `true`, `false` or `unknown` with evidence. Version 0.1.0; entrypoints: api, cli.

## How it works
- One request, one assertion, one verdict. The module keeps nothing, starts nothing by itself and stops nothing: what a verdict means is up to who asked. A `check` step with `assert` in `workflows` (0.3.0 or newer) is the pre- or postcondition of the steps around it: it passes only on `true`, else that step fails and marks its own run.
- What it is not: the `condition` of a workflow's check compares what agents said, and `evaluations` judges finished jobs. This module only looks at the computer.
- Kinds:
  - `file`: `path` is a regular file and, with `matches`, its content matches the RE2 pattern (`(?m)` lets `^` and `$` mean lines).
  - `json`: `path` holds exactly one valid JSON value.
  - `git`: with `clean`, nothing in the repository of the directory is changed or untracked; with `since`, HEAD has a commit that the given commit does not have, or one made after the given time. Both together must hold. The result carries `head`.
  - `port`: something accepts a connection on `127.0.0.1` or `::1`; no byte is sent.
  - `command`: a command of the config exits 0. Its output is thrown away.
- `false` means looked at and not so. `unknown` means it could not be told: no permission, a link, a secret name, too large, too slow, no repository, a command that did not start or was killed. `not: true` turns `true` and `false` round and leaves `unknown`.
- Evidence names the path, sizes, counts and exit codes, never the content of a file or the output of a command.

### Bounds
- Places: a request's directory must lie in `paths.roots`, which is empty by default. `dir` in the config is the human's own word and needs no root. Files are opened through a handle of the root that no path leaves, and a link anywhere below it is not followed: the answer is `unknown`.
- Secrets: names such as `.env*`, `.git`, `.ssh`, `secrets`, `id_*`, `*.pem`, `*.key`, `credentials*`, `*.local.toml` and those of `paths.deny` are never looked at. The answer does not even say whether they are there. A secret in a file with a harmless name is not recognized: keep such places out of the roots.
- Asking again and again with other patterns would read a file bit by bit, so only the human and `gates.step_actors` declare assertions. Everyone else checks the named ones, without commands.
- Commands: argv from the config, no shell, nothing of a request in it, a small environment (`PATH`, `HOME`, `LANG`, `LC_ALL`, `TMPDIR`, `TZ`), no input. After `seconds` it is killed with its children; what it leaves running is killed too.
- A command that builds or tests a directory runs what agents wrote there, with your rights. Name such a command only when you would run it yourself; give it a `dir` when it belongs to one place. It may run twice.
- Git: only reading commands; hooks, monitors, pagers and fetches named by the repository do not run. When the repository's settings name a filter program, `clean` is `unknown`. Your global git settings are not read, so files that only your global ignore list hides count as untracked. The inside of submodules is not looked at.
- Whoever can write in a repository can hide changes (`.gitignore`, `git update-index`) and set commit times. `since` with a commit is harder to fool than with a time.
- Time: a request ends within 27 s, since the core stops a run after 30. A test suite that takes longer cannot be a named command yet.

### Requests
- `api` reads one JSON request on stdin, `{"op": "OP", …}`, and answers `{"ok": true, "op": OP, "data": {…}}` or `{"ok": false, "op": OP, "error": {"code": CODE, "message": TEXT}}`; `cli` turns `VERB ARGS` into the same, `--json` prints the same document. Unknown fields are errors.
  - `check` — `name`, or `assert` (`kind` and its fields as in the config, without `name`, `dir`, `command`, `seconds`), and optional `dir`; `{name, kind, verdict, evidence, head, took_ms}`. `verdict` is a text.
  - `list`; `{assertions: [{name, kind, needs_dir}]}`, for the human with the whole `assertion`.
  - `config` — human only: it holds the commands.
- Exit codes: 0 ok, 1 `internal`, 2 `invalid`, 3 `not_found`, 5 `config`, 7 `forbidden`. `cli check` without `--json` ends with 0 only for `true`, 8 for `false` and 9 for `unknown`, so `&&` in a script is safe. With `--json` and in `api` every verdict exits 0: read `verdict`.
- Event: `assertions.checked` (subject `assertion/NAME`, or the kind of a declared one; payload: name, kind, verdict, took_ms), without paths or patterns.
- Limits of 0.1.0: the `worker` knows no conditions of its own, so a single job gets them as a workflow of one step with checks around it. There is no page; workflows show the evidence.

## Configuration
- `enabled` (boolean, default `false`) — whether the module is on before any `kombinat module enable` or `disable` ran.
- `assertions` (array of tables, default one empty entry that names nothing) — the named assertions: `name`, `kind`, `dir`, `path`, `matches`, `clean`, `since`, `port`, `command`, `seconds` (1–25), `not`. A field that the kind does not use is an error.
- `paths.roots` (array of absolute paths, default `[]`) — where the directory of a request may lie; never `/`.
- `paths.deny` (array of patterns for one name, default `[]`) — never looked at, on top of the built-in names.
- `limits.file_max_bytes` (integer 1024–16777216, default `1048576`) — the largest file whose content is read.
- `limits.command_seconds` (integer 1–25, default `20`) — the time of a command without `seconds`.
- `gates.human_actors` (array, default `["cli", "web", "tui"]`) — who counts as the human.
- `gates.step_actors` (array, default `["module:workflows"]`) — who else may declare assertions and run named commands.

## Setup
- Prerequisites: Go to build; `git` for the kind `git`.
- Grants: none. A module that asks this one needs `modules.call`; `workflows` has it with `"workflows:*"`.
- In `config/assertions.local.toml`, for example:
  ```toml
  [[assertions]]
  name = "tests-pass"
  kind = "command"
  command = ["go", "test", "./..."]

  [paths]
  roots = ["/home/me/projects"]
  ```
- Enable: `kombinat module enable assertions`.
- Verify: `kombinat module run assertions -- check '{"kind": "file", "path": "README.md"}' --dir /home/me/projects/one` says `true` or `false`; `unknown` comes with its reason.
- Standalone: `go run ./src/cli check '{"kind": "port", "port": 2137}'` works without the core, with the defaults.

## Agent setup
You may run `list` and check a named assertion that is no command: `kombinat module run assertions -- --json check NAME --dir DIR`. Say `unknown` when it is unknown; never report it as passed. When you draft a workflow, put checks with `assert` around the steps whose result plain code can tell. You cannot declare a command: ask the human to name one. `ASSERTIONS.md` lists the invariants.
