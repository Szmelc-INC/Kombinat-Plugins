# Sessions — assertions
> Deterministic invariants that gate every action.

- Invariant: the module never writes, renames or deletes anything in a source directory; check: `tests/sessions.sh` compares it before and after.
- Precondition: `page`, `text`, `picture`, `files` and `file` are refused with exit 7 for an actor outside `gates.human_actors`.
- Precondition: `file` answers only for a path the named session wrote or edited; anything else exits 3.
- Precondition: a session id holds letters, digits and hyphens only, so it cannot leave the source directory.
- Invariant: run output never enters the event log (`log_stdout` is false); events hold titles, projects and reasons with credential shapes masked.
- Invariant: one change of state gives one event; a first look, or one after five minutes, gives none.
- Fallback: when notifications cannot be sent, the event is still written and the problem goes to the worker's log once.
