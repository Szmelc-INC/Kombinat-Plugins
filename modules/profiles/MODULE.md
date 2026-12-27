# Profiles
> Named bundles of enabled modules with the human's display name, switched and switched back in one call, exported and imported as JSON; never touches secrets. Version 0.1.1; entrypoints: cli.

## How it works
- A profile is a name (kebab-case), an optional display name and a list of modules, each `on` or `off`. Modules a profile does not list are never touched. Profiles live in `KOMBINAT_DATA/profiles.json`, replaced by one rename on every change.
- `save NAME [--display-name TEXT]` stores which modules are on now; `set NAME MODULE=on|off … [--drop MODULE] [--display-name TEXT]` creates or edits one by hand; `list`, `show NAME`, `delete NAME` (not the active one).
- `switch NAME` turns the listed modules on (enable, or start when enabled but stopped) and off (disable) through the module bus, so the core's own lifecycle checks (validity, dependencies) apply and every change is one `core.module.*` event by `module:profiles` that names who asked (`origin`). It remembers the state before of what it changed, and `back` restores exactly that (and `back` again redoes it). `back` records on or off only: a module that was enabled but stopped before a switch comes back enabled and running. A module the core refuses is reported and the rest still switch; the run then exits 6 and `back` undoes what did change.
- Protected modules (`profiles.protected`, and `profiles` itself always) can never be listed in a profile, saved, imported or switched, so no profile can take away the panel, the control module, the workshop or the way back.
- `export NAME` prints `{"kombinat_profile": 1, "name", "display_name", "modules"}`; `import [--force]` reads that document on stdin (through the core: `kombinat module run --stdin profiles -- import < FILE`) and checks it like any edit. A profile holds module names and states only: no config, no secret, no path.
- `whoami` prints the human's display name: the active profile's, else `profiles.display_name`.
- `--json` before the command prints JSON. Exit codes: 0 ok, 2 usage or invalid profile, 3 not found, 4 conflict, 5 config or no bus, 6 a lifecycle call failed.
- Events: `profiles.saved`, `profiles.switched`, `profiles.back` (payload: changed, skipped, failed modules), `profiles.deleted`, `profiles.imported`.

## Configuration
- `enabled` (boolean, default `false`) — whether the module is on before any `kombinat module enable` or `disable` ran.
- `profiles.protected` (array of module names, default `["profiles", "control", "interfaces-web", "interfaces-tui", "workshop"]`) — modules no profile may list or switch.
- `profiles.max` (integer 1–500, default `50`) — how many profiles may be stored.
- `profiles.display_name` (string, default `""`) — the display name when the active profile names none.

## Setup
- Grants: `modules.lifecycle` (`DECISIONS.md` 39), granted for this shipped module in `config/core.toml`; `list`, `show`, `export` and `whoami` need no grant. A grant change applies after a server restart.
- Prerequisites: Go (the core builds the entrypoint on its first run).
- Enable: `kombinat module enable profiles`, then `kombinat module run profiles -- save work --display-name Ala` and `kombinat module run profiles -- list`.

## Agent setup
An agent may read profiles (`list`, `show`, `whoami`, `export`, with `--json` first). Switching changes which modules run for everyone: an agent switches only when the human asked for that profile by name, and says what changed and that `back` undoes it. Config overrides and agent sets per profile are not part of 0.1.x (queue notes).
