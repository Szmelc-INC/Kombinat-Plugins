# Wiki — assertions
> Deterministic invariants that gate every state-changing action (`AGENTS.md`, The one law). An action that fails an assertion is rejected, logged as an event, and the core stays up.

- Precondition: `enable` and `start` are rejected unless `kombinat module check` reports `wiki` valid.
- Precondition: every run is rejected (exit 2) unless `KOMBINAT_DATA` is an absolute path and the config passes its checks (ranges, lists, `pack.tree_bytes` at most half of `pack.part_bytes`, valid `redact.patterns`).
- Precondition: `pack`, `put` and `check` are rejected (exit 2, or 3 for an unknown id) unless UNIT is a kebab-case id that `units` lists; a unit comes only from `raw.units`, never from an argument path.
- Precondition: `put UNIT` (an article) is rejected with exit 2, before anything is written, unless the answer is UTF-8 with frontmatter holding a one-line `title` and `summary`, every section of `WIKI.md` in order, and a body of at most `article.max_bytes`; `put UNIT --part K` unless it holds the line `NOTES part K/N`.
- Invariant: no file below a directory named `secrets`, no hidden path, no symlink, no secret-shaped file name and no file over `raw.max_file_kb` is ever read into a pack; check: `pack UNIT --data-only` never names one.
- Invariant: secret-shaped text is replaced by `[redacted]` in every pack, note and article; check: `grep -a` for a known secret value under `var/modules/wiki/` and in the `pack` output finds nothing.
- Invariant: `put` stamps `unit`, `source`, `source_rev`, `generated` and `agent` itself; an agent's values for them are ignored. An article is `fresh` exactly when its `source_rev` equals the unit's revision; check: `units` right after `put`.
- Precondition: `tick` is rejected (exit 7) unless the actor is in `gates.human_actors` or `gates.tick_actors`, or there is no actor; it sends nothing unless `run.on` is true.
- Precondition: a pack is sent only when no other job of the run is open, inside `run.from`–`run.to`, for a unit that `units` lists now, to one named agent; with `run.agent` empty only to a fleet agent of kind `local` that the dispatcher places on this machine; never to an agent the dispatcher marks `free` unless `run.allow_sharing` is true.
- Invariant: a round takes at most `run.units` units and a unit at most `run.tries` refused answers, failed jobs or lost sends; check: the `wiki.pack.sent` events between `wiki.round.started` and `wiki.round.finished`.
- Invariant: a pack whose send was interrupted is sent again only after its title was found neither at the dispatcher nor at the worker; check: the titles in `dispatcher list --status all` are unique.
- Invariant: an answer of the scheduled run is stored only through the same function as `put`, stamped with the revision that was packed, and never printed, run or logged.
- Invariant: `units`, `pack`, `check`, `status`, `prompt` and `config` write nothing; articles and notes are written through a temporary file and a rename.
- Invariant: event payloads carry counts, parts, unit ids, agent names, job numbers, fixed reasons and revisions only, never raw text, article text or paths; check: `kombinat --json log --tail 20` for `wiki.*` actions.
- Fallback: on assertion failure — the run exits non-zero with the reason on stderr, no file is written, no event is written, and the core logs the failed `core.module.run`.
