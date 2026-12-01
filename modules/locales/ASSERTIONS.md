# Locales — assertions
> Deterministic invariants that gate every state-changing action (`AGENTS.md`, The one law). An action that fails an assertion is rejected, logged as an event, and the core stays up.

- Precondition: `draft` is rejected unless `draft.command` is set, `KOMBINAT_DATA` is absolute, the module exists and the locale is a valid code other than `lookup.fallback`.
- Precondition: module names and locale codes match their patterns before they become part of a path; check: `php -f modules/locales/src/cli.php -- pack ../x; echo $?` prints `2`.
- Invariant: `draft` writes only under `KOMBINAT_DATA/drafts/`; no command writes into `packs.dir`; check: `git status --porcelain modules` is unchanged by a draft.
- Invariant: every drafted text has exactly the placeholders of its source text, and no valid text a pack already has is replaced.
- Invariant: one draft run per pack at a time; a second run exits 1 without touching the draft.
- Fallback: on assertion failure — non-zero exit, an error on stderr (CLI) or `ok: false` (API), the failed run in `core.module.run`, the previous draft file kept whole.
