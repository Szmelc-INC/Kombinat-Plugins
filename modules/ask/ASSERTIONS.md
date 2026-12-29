# Ask — assertions
> Deterministic invariants that gate every action.

- Precondition: a question goes only to agents the fleet lists with tier `read` and neither the access `full` nor `look`, that can run here; one other name refuses the whole question before anything is sent (exit 2).
- Precondition: with an agent marked `shared` among them, nothing is sent without `--share` (`"share": true`).
- Invariant: this module starts no agent; every answer belongs to a job of the worker. A job the worker froze with another tier than `read` is cancelled and its answer is `failed`.
- Invariant: it never approves anything; a job in `pending_approval` stays open until the human decides.
- Invariant: the question is on the disk, with its number, before the first agent gets it.
- Invariant: a final answer never changes, and it stays readable when the worker has forgotten its job.
- Invariant: questions and answers never enter the event log through this module (`log_stdout` is false; events hold numbers, agent names and sizes); its files have mode 0600.
- Invariant: only finished questions are forgotten, the oldest first, beyond `history.keep`; numbers are never used twice.
- Invariant: control and bidirectional characters are dropped from answers before they are kept.
- Fallback: when the worker cannot be asked, `show` gives what is known with a `note`; the question stays open.
