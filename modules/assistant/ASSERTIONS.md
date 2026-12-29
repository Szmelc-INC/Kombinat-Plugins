# Assistant — assertions
> Deterministic invariants that gate every action.

- Precondition: nothing changes in another module without a confirmation by an actor of `gates.confirm_actors`, with the digest of what was shown, before the proposal expires; it works once. An actor of `gates.low_risk_actors` (none by default) confirms the same way, but only actions of low risk. `module:voice` in `gates.confirm_actors` is an invalid configuration.
- Precondition: only kinds of the closed list are proposed, only while the module that carries them out runs, and gated ones only while that module's own `gates.human_actors` lists `module:assistant`.
- Precondition: arguments are decoded strictly; an unknown field, a wrong type or a value outside its list leaves the action out, with the reason in `problem`.
- Invariant: `title` and `details` come from the checked arguments and from the modules, never from the model's prose.
- Invariant: `task.send` with `auto` asks the dispatcher only for an agent whose work needs no tools; which one it is may change until it starts, as the proposal says.
- Invariant: right before the deed the plan is made again; when it differs from what was confirmed, nothing is done and the action is `failed`.
- Invariant: an action is marked before it begins, so a crash never repeats it; a confirmed action that was not begun is never begun later.
- Invariant: the model is a job of the worker or the dispatcher with tier `read`, without tools (never the access `look`) and without a directory. A job of another tier, or one that waits for a stamp, is cancelled and the turn fails.
- Invariant: with `agent.live` the model is a Claude Code of an agent that passes the same checks (driver `claude`, tier and access `read`, `shares_prompts` or `agent.share`), started with `--restricted --tools "" --strict-mcp-config --no-session-persistence` in an empty directory, without any `KOMBINAT_*` variable; check: `tests/assistant.sh`.
- Invariant: two conversations never share a live program, and neither do sentences of `remote.actors` and others of one conversation. It ends with the engine, when idle, and when its conversation is forgotten.
- Invariant: an early part of an answer is masked like the finished one, ends with a sentence or line and never inside quotes, so it is a beginning of the finished text; it proposes nothing, and `assistant.speaking` holds no text.
- Invariant: `prompt.about` comes from the configuration alone and never goes along with a sentence of `remote.actors`.
- Invariant: a turn sends at most two jobs, also across a restart of the engine: the second only after the first one asked to look something up.
- Invariant: what can be looked up is a closed list of reads (`look.allow`), at most four at once and once per turn; ids and words are checked, and the result is masked, bounded and framed as data. None of them changes anything.
- Invariant: for a sentence of an actor in `remote.actors` nothing outside `remote.state` and `remote.look` is read; by default no text or title of a conversation, no note, no journal, no log and no result of work gets into the prompt, neither from the state, nor from a lookup, nor from earlier turns that were answered with more.
- Precondition: such an actor may use only conversations that begin with its own name, and of them see, confirm and reject only what it asked itself (exit 7).
- Invariant: a job of this module, which holds a whole conversation, is never looked up, whoever asks.
- Invariant: titles, results, answers and earlier turns reach the model only as JSON inside a frame with a random name; `<` and `>` are escaped in it.
- Invariant: sentences, answers and foreign texts are masked before they are kept, sent or shown; events and the log never hold them (`log_stdout` is false); files have mode 0600.
- Invariant: conversations, turns and days are bounded by `keep.*`; a conversation with open work is not pruned.
- Invariant: it never stamps a request, never changes a module's lifecycle, configuration, secrets or grants, and has no action for it.
- Fallback: an unreadable answer, a slow or missing model, a used-up limit or a missing module fails the turn with `problem` and proposes nothing.
