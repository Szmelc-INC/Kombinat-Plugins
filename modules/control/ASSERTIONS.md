# Control panel — assertions
> Deterministic invariants that gate every state-changing action (`AGENTS.md`, The one law). An action that fails an assertion is rejected with its exit code, changes nothing and emits no event, and the core stays up.

- Precondition: every request is rejected (exit 2) unless `op` is known and every field is one that op takes.
- Precondition: `unit` and `logs` are rejected (exit 3) for a unit outside `units.names` (`logs` also takes the update's own unit).
- Precondition: `kill` is rejected (exit 3) unless the process is in the list that `processes` answers, and (exit 4) when `start` names another process.
- Precondition: `update` is rejected (exit 4) while one runs, on another branch than `update.branch`, with changed tracked files or with own commits.
- Precondition: an action whose `allow` key is off is rejected (exit 4).
- Invariant: an update changes the checkout and `bin/` only after the new commit was built and every module of it validated; the checkout only moves by fast-forward; check: `tests/control.sh` with a commit that does not build.
- Invariant: no program runs through a shell with outside text in it; the update's values reach `src/update.sh` as arguments.
- Invariant: every action emits exactly one `control.*` event; check: `kombinat --json log --tail 1 | jq -r '.[0].payload.events'` prints `1` after an action.
- Fallback: on assertion failure — the answer carries `ok: false` with the error code and message, and only the core's `core.module.run` records the attempt; a failed update leaves the old version running and says at which step it stopped.
