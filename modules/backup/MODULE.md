# Backup
> A copy of this Kombinat once a day and on request, checked after writing, the newest ones kept. Version 0.1.0; entrypoints: api, cli, worker.

## How it works
- **What goes in:** every SQLite database under `var/` (the core's event log and module states, and those of the modules), `config/*.local.toml`, and the files under `var/modules/`. This module reads the data of all others: that is its one job, and it writes to none of them.
- **What never goes in: the `secrets` directory, and files or folders that hold logins, tokens or keys** (names with token, secret, password, credential or API key, `*.pem`, `*.key` and the like, `.env*`, the panel's logins and sessions, the private key of `coop`). No setting changes that. After restoring, these are entered or made again. The names decide: a password somebody typed into a conversation or a setting is copied with it.
- **Also left out:** `exclude.paths` (data that can be fetched again), files larger than `limits.file_mb`, links, sockets, locks and temporary files. Everything but the last two is listed with its reason in the copy's `manifest.json`.
- **Databases** are read through SQLite (`VACUUM INTO`, in one read transaction), never as open files, so a copy holds one consistent state while the programs go on writing. Each is checked with `PRAGMA integrity_check`. A damaged database fails the whole copy; earlier copies stay.
- **A copy** is a folder `kombinat-backup-YYYYMMDDTHHMMSSZ` (UTC) in `target.dir` with `files/` (paths as in the installation), `manifest.json` (sizes, SHA-256, modes, what was left out), `SHA256SUMS` and `backup.json` (whose copy it is). It is written under a hidden name ending in `.partial`, read back and compared, and renamed at the end: a folder with the final name is whole.
- **Retention:** the newest `keep.copies` stay. Only folders with the exact name, the marker of this installation (host name and path) and a readable manifest are deleted, and none that holds a file this module did not put there. Leftovers of an interrupted run are removed by the next one. A failed copy deletes no earlier one.
- **When:** the `worker` entrypoint looks once a minute; a copy is due when the newest one is older than the last `daily.hour`, so a day the computer was off is made up for after the start. After a failure it waits `daily.retry_minutes`.
- **Privacy:** copies hold private data in the clear: conversations, tasks, memory. Files are 0600 and folders 0700; on a Windows drive the rights of the Windows folder apply instead, so choose one that only you can open and that no program shares. Events and logs hold counts, sizes and reasons, never names or content of files. `log_stdout` is false.
- Input: `api` reads one JSON request on stdin, `{"op": "OP", ...}`, and answers `{"ok": true, "op": OP, "data": {...}}` or `{"ok": false, "op": OP, "error": {"code": CODE, "message": TEXT}}`; `cli` turns `VERB ARGS` into the same request.
  - `status`; `{last, known, copies, target, failed, running, daily, keep}`. `last` is the newest copy that is really in the folder; `known` the last one made when the folder cannot be looked at.
  - `now`; `{done, copy}`, for `gates.human_actors`. The worker makes it when it runs with the same settings, since the core ends a run after 30 seconds; `done` is false when that takes longer than 20 seconds. Otherwise the run makes it itself.
  - `check` — optional `name`; `{name, good, files, bad}`. Reads every file again and opens every database from a working copy. `config`.
- Events: `backup.made` (subject: the name; files, bytes, databases, counts of what was left out, removed copies) and `backup.failed` (`code`, `why`: `daily` or `asked`), one for each failed attempt.
- Exit codes: 0 ok, 1 `internal`, 2 `invalid`, 3 `not_found`, 4 `conflict` (a copy is being made), 5 `config`, 7 `forbidden`, 10 `target`, 11 `space`, 12 `database`, 13 `unreadable`, 14 `damaged` (also a `check` that finds damage).
- Page (`ui/page.js`): the last good copy, the folder, what went wrong last, the list with a check for each, and a button that makes one now.
- Limits of 0.1: every copy is a full one; about 50 small files a second go to a Windows drive, so a `check` of several thousand files does not end within the core's 30 seconds for one run (`sha256sum -c` does it without that limit); it is not encrypted; restoring is by hand; tracked files and installed modules are not in it, since git and the workshop bring them back.

## Configuration
- `enabled` (boolean, default `false`) — whether the module is on before any `kombinat module enable` or `disable` ran.
- `target.dir` (absolute path, default `""`) — the folder of the copies. `""` is `var/modules/backup/copies`, on the same disk as the installation. Only the last part is made when it is missing; a `/mnt/X` drive that is not mounted is an error, never a new folder.
- `keep.copies` (integer 1–365, default `14`) — how many of the newest copies stay.
- `daily.enabled` (boolean, default `true`) — one copy a day by itself.
- `daily.hour` (integer 0–23, default `12`) — from this hour, local time.
- `daily.retry_minutes` (integer 5–1440, default `60`) — minutes to the next attempt after a failure.
- `limits.file_mb` (integer 1–4096, default `64`) — larger files are left out; databases always go in.
- `limits.total_mb` (integer 1–1048576, default `2048`) — a larger copy fails.
- `exclude.paths` (array of paths under `var/modules`, default `["workshop/repo.git", "workshop/trash"]`) — what can be fetched again.
- `gates.human_actors` (array, default `["cli", "web", "tui"]`) — who may start a copy.

## Setup
- Prerequisites: PHP 8.1 or newer with `pdo_sqlite`.
- Grant, for the daily copy: add `"backup:worker"` to `modules.grants` in `config/core.local.toml` (repeat the entries of `config/core.toml`: lists are replaced, not merged) and restart the core. `now` works without it.
- Settings in `config/backup.local.toml`, for example from WSL to a Windows folder: `[target]` and `dir = "/mnt/c/Kombinat-Backup"`. The worker reads them when it starts: `kombinat module stop backup`, then `start`.
- Enable: `kombinat module enable backup`.
- Verify: `kombinat module run backup -- now`, then `kombinat module run backup -- check`.

## Restoring
By hand, on purpose: it replaces what is there now. `ROOT` is the installation, `COPY` the folder of one copy.
1. Install Kombinat and its modules if they are gone, with the same or a newer version than the copy comes from.
2. Check the copy: `cd COPY && sha256sum -c SHA256SUMS`. Every line must say OK; otherwise take another copy.
3. Stop Kombinat: `kombinat serve` and every interface. Nothing may have a database open.
4. Put the present data aside instead of deleting it: `mv ROOT/var ROOT/var.before`. This also takes away `-wal` and `-shm` files, which must never lie next to a restored database.
5. Copy: `cp -R COPY/files/. ROOT/`. That brings back `var/` and `config/*.local.toml`.
6. Give it to yourself alone: `chmod -R u+rwX,go-rwx ROOT/var`.
7. Start Kombinat and look at `kombinat module list` and `kombinat log --tail 5`.
8. Enter again what is never copied: files in `secrets/` that are gone (the core makes its own API tokens), logging in to the panel, pairing in `coop`.
9. When everything is right, delete `ROOT/var.before`. Copies in the default folder are in there too: move `var.before/modules/backup/copies` first.
- One module only: stop Kombinat, put `ROOT/var/modules/NAME` aside, and copy `COPY/files/var/modules/NAME` in its place.

## Agent setup
You may run `kombinat module run backup -- --json status` and `check` to say when the last good copy was made and whether it is whole. You do not start copies: `now` answers `forbidden`, because each new copy pushes out the oldest. Never open, move, change or delete the files of a copy; they hold the human's private data. Never restore by yourself: give the human the steps above. `ASSERTIONS.md` lists the invariants.
