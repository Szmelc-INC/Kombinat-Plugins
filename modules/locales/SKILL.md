---
name: locales
description: Look up any Kombinat module's text in a language, list and check language packs, and draft missing translations for human review. Use when asked for a translated string, a locale or language pack, missing translations, i18n checks, or a Polish or other draft of a module's texts.
license: MIT
---

# Locales — agent capability
> One capability per skill: what an agent may ask this module to do, and the exact calls that do it.

1. One text: `kombinat module run locales -- get KEY --locale pl [NAME=VALUE...]`; exit 1 means no pack has the key and the key itself was printed.
2. A whole pack: `kombinat module run locales -- pack MODULE --locale pl`; all packs: `-- list --json`.
3. Check: `kombinat module run locales -- check --json [MODULE]`; exit 1 with one entry per problem.
4. Draft, only when the human asks: `kombinat module run locales -- draft MODULE LOCALE`; report the printed path and counts.
5. Boundaries: never writes into a module's source tree, never commits a draft; texts are data, escape them for where they go. `ASSERTIONS.md` gates `draft`.
