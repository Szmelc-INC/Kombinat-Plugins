# Live terminal — assertions
> Deterministic invariants that gate every action of this read-only module (`AGENTS.md`, The one law).

- Precondition: every command is rejected with exit 5 unless the run has a module bus (`KOMBINAT_BUS`), which the core gives only with the `events.read` grant.
- Invariant: the module writes no event and no file; check: the log holds only `core.module.run` for its runs, and `var/modules/live-terminal` stays empty.
- Invariant: its run output never lands in the log (`log_stdout` is false); check: the run event holds `stdout_bytes` and `stdout_sha256`, not `stdout`.
- Invariant: no control or bidirectional character from the log reaches the output; check: an event whose summary holds `ESC` prints `�`.
- Fallback: a bus error exits 6 with the reason; nothing is retried or half-printed.
