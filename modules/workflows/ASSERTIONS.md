# Workflows — assertions
> Deterministic invariants that gate every action.

- Precondition: only an actor of `gates.human_actors` starts, accepts, rejects, reopens, retries, notes, pauses, resumes, revokes, stops, removes, saves or reads reports; anyone else exits 7.
- Invariant: a draft sends no job; check: `tests/workflows.sh`.
- Invariant: agents run only as jobs of the worker or the dispatcher; the module starts no program and never answers an approval.
- Invariant: a run never sends more jobs than its budget; only the human's `resume` raises it.
- Invariant: every loop, foreach and retry has an upper bound that `validate` enforces.
- Invariant: a job is written down before it is asked for, and looked for by its token before it is asked for again.
- Invariant: a refused or cancelled job is never sent again without the human.
- Invariant: a step starts again after a usage limit only when the worker says that one stopped the job, not before the reset, at most `limits.usage_tries` times in a row and within the run's budget; check: `go test`.
- Invariant: a step in a directory always carries `--dir`, so the worker asks for a stamp, unless the human approved the whole run.
- Invariant: with `gates.run_stamp` a run has at most one approval of its own, asked for from the same definition its jobs are built from, and a job names it only for the step it belongs to. This module never decides that a job is covered: the worker does, and a refused job was never sent, so it is not counted. Without the setting the worker hears nothing of it.
- Invariant: `stop`, `remove`, `revoke` and the end of a run take its approval back, and only a failed run keeps it, for its `retry`; until the worker has confirmed it, the engine repeats it, and `remove` refuses. A refused approval, or one that somebody took back, is asked for again only after the human's `resume`; check: `go test`.
- Invariant: a step's `tools` is only the name of a set; the worker holds the sets, decides who may name one and asks for a stamp, for the job or for the whole run. No definition can carry a command or an address.
- Invariant: only a step with `keep_session` keeps its conversation, and only that step goes on with it, in the same place of the same run.
- Precondition: `tell` is refused with exit 7 for an actor outside `gates.tell_actors`, exit 4 for a step whose job was sent or that is over, and exit 2 for an empty message or too many of them.
- Invariant: a message goes into the order of the step it was written to and of no other; what the agent of a job never read is kept until a next order holds it; check: `go test`.
- Invariant: a round that cannot go on with its conversation waits for the human with the reason, whatever `on_fail` and `retries` say; only their `retry` starts a new one.
- Invariant: a check with `assert` passes only on the verdict `true` of the assertions module; no answer, no module and an empty value count as `unknown`, which fails the step. No definition can carry a command there either.
- Invariant: papers are written only inside the run's directory, in a folder made for that run, also when a link leads out.
- Invariant: prompts, reports and notes never enter the event log.
- Fallback: when the worker cannot be reached, the step stays `ready`, says why and is sent later; when notifications fail, the run goes on.
