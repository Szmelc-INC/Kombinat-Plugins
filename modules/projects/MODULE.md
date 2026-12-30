# Projects
> One card per project: its folders, what agents may and must not do there, and the next step. Version 0.1.0; entrypoints: api, cli, and a page in the web panel.

## How it works
- A card has `title` (80 bytes), `about` (300), `folders[]`, `exclude[]` (closed folders inside them), `may[]` and `never[]` (short sentences, 300 bytes each), `knowledge[]` (files or folders, only pointed at) and `shape` (`house`, `bug`, `cube`, `crack` or `tower`: the solid on the page); at most 20 lines each. Beside it a project has a `name` (kebab-case) and `next`, the next step.
- Two versions: `live` is confirmed and in force, `draft` is a proposal. `set` changes the draft, starting from the open draft, else from the live card; the human puts it in force with `confirm` or drops it with `reject`. A rejected proposal for a new project removes the project. `next` changes at once, for everybody.
- `stamp` names one state of the draft. `confirm` and `reject` with a stamp refuse a proposal that was changed after the human read it; the page always sends it. `set` with `"confirm": true` is the human's own edit: it goes in force at once and leaves an open proposal alone, unless the edit carries the proposal's stamp and so takes its place.
- Paths: `C:\Work\x` and `C:/Work/x` become `/mnt/c/Work/x`, `\\wsl.localhost\NAME\srv\x` becomes `/srv/x`. Comparing follows links and does not tell capitals apart on Windows drives. A whole disk is refused, and so is a folder that another confirmed project has.
- `match` finds the confirmed project with the longest folder that holds a directory. `rules` adds whether the directory is closed, by the closed folders of every confirmed project, and `text`, ready for an order: bans, closed folders, how to hand the work in (`review.hint`), what is allowed, where the knowledge is. It has at most 3000 bytes; bans and closed folders are never cut.
- A directory above a closed folder is not `excluded`: the text names the closed folder instead. The module says what holds; whoever starts agents has to ask it and act on the answer.
- Input: `api` reads one JSON request on stdin, `{"op": "OP", ...fields}`, and answers `{"ok": true, "op": OP, "data": {...}}` or `{"ok": false, "op": OP, "error": {"code": CODE, "message": TEXT}}`.
  - `list`; `{projects: [PROJECT], human}`. `show` — `name`; `{project}`. `config`.
  - PROJECT: `{name, title, about, shape, live, live_at, draft, draft_by, draft_at, stamp, next, next_by, next_at}`; `title`, `about` and `shape` come from the live card, else from the draft.
  - `set` — `name`, `card` (any of the fields above, also `next`; what is missing stays), optional `confirm` and `stamp`. `next` — `name`, `text`. `confirm`, `reject` — `name`, optional `stamp`. `remove` — `name`.
  - `match` — `dir`; `{project, title, folder}`. `rules` — `dir`; `{project, title, excluded, excluded_by, closed, text}`: `project` is `""` without one, `excluded_by` the project that closed the folder `closed`.
- Commands (`kombinat module run projects -- [--json] COMMAND`): `list`, `show NAME`, `set NAME` (the card as JSON on stdin, with `kombinat module run --stdin projects -- set NAME`), `next NAME TEXT...`, `confirm NAME [STAMP]`, `reject NAME [STAMP]`, `remove NAME`, `match --dir PATH`, `rules --dir PATH`, `config`.
- Exit codes: 1 `internal`, 2 `invalid`, 4 `not_found`, 5 `config`, 6 `conflict`, 7 `forbidden`.
- Events: `projects.proposed`, `projects.confirmed`, `projects.rejected`, `projects.removed`, `projects.next`, with the project's name only.
- Page (`ui/page.js`): a tile per project with its solid; the page of one project (`#/m/projects/NAME`) with its rules, places, an open proposal as a difference with Confirm and Reject, and a form. From the `review` module it reads how much waits to be looked at (`counts`) and the latest work (`list --project NAME`); without that module both are left out.
- Limits of 0.1.0: the core gives every command in a terminal the actor `cli`, also one an agent types there. To let only the panel decide, set `gates.human_actors = ["web"]`.
- Tests: `tests/projects.sh`, `tests/page.sh` and `go test`.

## Configuration
- `enabled` (boolean, default `false`) — whether the module is on before any `kombinat module enable` or `disable` ran.
- `limits.projects` (integer 1–200, default `60`) — projects kept, proposals included.
- `review.hint` (boolean, default `true`) — the rules also tell the agent to hand its work in through the `review` module; set it to `false` without that module.
- `gates.human_actors` (array of actor names, default `["cli", "web", "tui"]`) — who may confirm, reject and remove.

## Setup
- Prerequisites: Go to build. Grants: none.
- Enable: `kombinat module enable projects`.
- Verify: `kombinat module run projects -- rules --dir /srv/nothing` prints `no project here`.
- Standalone: `KOMBINAT_DATA=DIR go run ./src/cli list` works without the core.

## Agent setup
Ask for `rules` before you work in a directory and keep to them; propose cards with `set` and leave the decision to the human (`SKILL.md`). `ASSERTIONS.md` lists the invariants.
