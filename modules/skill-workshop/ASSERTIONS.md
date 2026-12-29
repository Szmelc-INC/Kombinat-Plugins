# Skill workshop — assertions
> Deterministic invariants that gate every action.

- Precondition: every operation but `list`, `read` and `config` is refused with exit 7 for an actor outside `gates.human_actors`, before anything is read, sent or written.
- Invariant: nothing is overwritten silently: an existing name exits 4 without `replace`, and what is replaced, edited or removed is in `skills-trash`.
- Invariant: no path leaves a skill's folder and no link is followed; a request names a skill by its key only.
- Invariant: a failed change leaves the installed skill as it was; a new version appears whole or not at all.
- Invariant: only `skillOverrides` changes in `settings.json`; a file that is no JSON object is left alone.
- Precondition: a session goes only to an agent with tier `read` and neither the access `full` nor `look`, never to one that shares prompts while `sharing.allow` is false.
- Invariant: with the sum of the shown text, exactly that text is sent, or nothing.
- Invariant: an agent's answer is a draft in the module's own data; it reaches the agent's directory only through the human's `save`.
- Invariant: no event and no log entry holds the text of a skill, a draft or a session (`log_stdout` is false).
- Fallback: without the grant or the other modules, installed skills are still listed and managed.
