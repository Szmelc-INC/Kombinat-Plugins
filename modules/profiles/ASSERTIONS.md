# Profiles — assertions
> Deterministic invariants that gate every state-changing action (`AGENTS.md`, The one law).

- Precondition: `save`, `set`, `import` and `switch` are rejected (exit 2) when a profile lists a protected module (`profiles.protected`, and `profiles` always); `switch` and `back` skip one anyway.
- Precondition: `switch`, `back` and `save` are rejected with exit 5 unless the run has a module bus with the `modules.lifecycle` grant.
- Invariant: a switch changes only modules its profile lists, each through the core's lifecycle call (one `core.module.*` event by `module:profiles` with `origin`); check: `kombinat log --actor module:profiles`.
- Invariant: `back` restores the state before the last switch of exactly the modules that switch changed.
- Invariant: a profile holds module names, on/off and a display name only; check: `export` prints no other key.
- Fallback: a lifecycle call the core refuses is listed in `failed` and in the `profiles.switched` event; the run exits 6 and leaves the rest switched, undoable with `back`.
