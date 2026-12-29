# Backup — assertions
> Deterministic invariants that gate every action. `tests/backup.sh` checks each of them.

- Precondition: `now` is refused with exit 7 for an actor outside `gates.human_actors`.
- Precondition: a copy starts only when the target is there, lies outside the installation (or is the module's own folder) and has enough free space.
- Invariant: nothing outside `target.dir` and `KOMBINAT_DATA` is written, renamed or deleted; live databases are opened read-only.
- Invariant: `secrets/`, token, login and key files are in no copy, whatever the settings say; each one found under `var/modules` is named in the manifest.
- Invariant: a database is copied only through SQLite and passes `integrity_check`; one that does not fails the whole copy.
- Invariant: a folder gets its final name only after every file in it was read back with the right SHA-256.
- Invariant: only finished copies with the marker of this installation are deleted, only after a new good one, and none that holds a foreign file.
- Invariant: events and logs hold no name and no content of a copied file.
- Invariant: one copy at a time (`run.lock`).
- Fallback: on failure `backup.failed` is recorded, `status` shows the reason, every earlier copy stays, and the leftover is removed by the next run.
