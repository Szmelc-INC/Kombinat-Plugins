# Sessions — assertions
> Deterministic invariants that gate every action.

- Invariant: the module never writes, renames or deletes anything in a source directory; check: `tests/sessions.sh` compares it before and after.
- Precondition: `page`, `text`, `picture`, `files`, `file` and `hide` are refused with exit 7 for an actor outside `gates.human_actors`.
- Precondition: `file` answers only for a path the named session wrote or edited; anything else exits 3.
- Precondition: a session id holds letters, digits and hyphens only, so it cannot leave the source directory.
- Invariant: the page writes only through the worker's `cli` as the panel's actor (`ctx.call('worker', ...)`), never to another module, and never stamps; check: `tests/page.sh`.
- Precondition: the page offers no box to write in for a conversation that is live and not run by a program (`entrypoint` beginning with `sdk`), that a module leads (unless its job is not over and the worker takes a message for it), or whose directory or tools the worker's settings do not allow the panel; whether one of the worker may go on is the worker's own answer (`reply`), and only a worker too old to give it is guessed from the requester; check: `tests/page.sh`.
- Invariant: a message that went is never shown as unsent, also when the list is read again before the worker answers, and one that was refused stays typed or readable; check: `tests/page.sh`.
- Invariant: a message to a job that is not over goes to that job only, by `tell`, and never queues one; one that came too late stays typed, and one the agent never got stays readable; check: `tests/page.sh`.
- Invariant: conversation text reaches the page as text nodes and pictures as canvas pixels from their bytes, never as HTML or by an address; check: `tests/page.sh`.
- Invariant: run output never enters the event log (`log_stdout` is false); events hold titles, projects and reasons with credential shapes masked.
- Invariant: one change of state gives one event; a first look, or one after five minutes, gives none.
- Invariant: a conversation that was open is on the list of lost ones after any pause, until it is open again, hidden, too old or one too many; two or more that go away together give one event and at most one notification.
- Invariant: a broken `watch.json` never costs the memory: the copy before it is read, and is never replaced by a broken one.
- Fallback: when notifications cannot be sent, the event is still written and the problem goes to the worker's log once.
