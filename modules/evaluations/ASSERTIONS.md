# Evaluations — assertions
> Deterministic invariants that gate every action.

- Invariant: with `judge.enabled = false` no job is ever queued; with it on, at most `judge.per_day` runs start within 24 hours, one at a time, and the run is counted before it is asked for.
- Invariant: a job asked for by `module:evaluations` is never evaluated.
- Precondition: a judge is named in `judge.agents`, has read access without tools, is in another pool than the author, and is marked as sharing prompts only when `judge.share` is true.
- Invariant: the sensors settle only `partial` and `failed`; a `pass` comes from a judge or the human.
- Invariant: a judge's verdict counts only in an object that holds the ticket made for that run, after the judged work was written; anything else is no verdict.
- Invariant: whatever is kept, logged or sent to a judge is redacted first and cut afterwards.
- Invariant: git runs only reading commands that start no program named in the repository, and never looks at the working tree.
- Invariant: every change of an agent's quality is one `evaluations.regulated` event with its evidence; an undo is one `evaluations.undone`, and the verdicts it rested on do not count again.
- Precondition: `decide`, `check` and `undo` are refused with exit 7 for an actor outside `gates.human_actors`, `tick` also admits `gates.tick_actors`.
- Fallback: when the worker or the fleet does not answer, the tick keeps its place in the log, says why in `status` and goes on next time.
