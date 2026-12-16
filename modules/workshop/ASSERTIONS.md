# Workshop — assertions
> Deterministic invariants that gate every state-changing action (`AGENTS.md`, The one law). An action that fails an assertion is rejected with its exit code, changes nothing and emits no event, and the core stays up.

- Precondition: every request is rejected (exit 2) unless `op` is known and every field is one that op takes; a plugin name is kebab-case, and a path has only plain parts: no `..`, no git metadata, no secret-, database- or override-shaped name, no link on the way.
- Precondition: `install`, `update` and `apply` are rejected (exit 4) unless the core validates the plugin on a throwaway root, its sources parse, its `enabled` default is `false`, it has a test, and its dependencies are in the modules directory. Links and special files are rejected (exit 2).
- Precondition: `import` is rejected (exit 2) for an archive with anything but plain files and directories under one valid name, a path a plugin may not hold, or more than `limits.*` once decompressed, before anything is written; then like `install` (exit 4), and for a name already in the modules directory.
- Precondition: `update`, `remove` and `apply` are rejected (exit 4) for a directory the workshop did not install, and, without `overwrite`, for one changed by hand.
- Precondition: `contribute` is rejected (exit 4) unless the draft is valid, holds no credential-shaped text and no path of the user's home, was forked from the newest version when the plugin exists, and raises its version. `sync` is rejected (exit 4) unless the module is bundled and the repository's copy is behind or missing, and there is no draft of that name.
- Invariant: the workshop never merges and never moves the target branch: it pushes only `plugin/NAME-TIME` branches and opens pull requests; check: `tests/workshop.sh`, whose stand-in `gh` refuses and reports any merge call.
- Invariant: no code of a plugin runs in the workshop; check: git hooks, filters and checkouts are unused, and validation only parses.
- Invariant: nothing is deleted: replaced and removed directories and files move to `trash/` in `KOMBINAT_DATA`.
- Invariant: every change emits exactly one `workshop.*` event with subject `plugin/NAME`; check: `kombinat --json log --tail 1 | jq -r '.[0].payload.events'` prints `1` after a change.
- Fallback: on assertion failure — the answer carries `ok: false` with the error code and message, a half-done swap is put back, and only the core's `core.module.run` records the attempt.
