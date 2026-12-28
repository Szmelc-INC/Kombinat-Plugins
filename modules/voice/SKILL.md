---
name: voice
description: Check whether talking to Kombinat works on this computer and say what is missing. Use when the human asks about voice control, dictation, the microphone, speech recognition or answers read aloud.
license: MIT
---

# Voice — agent capability
> One capability: say whether voice works, and what it lacks.

1. State: `kombinat module run voice -- --json status`. `data.ready` says whether speech is recognised, `data.missing` names what is not there (`program` or `model`), `data.assistant.state` and `data.tasks.state` are `ok`, `off` (not running) or `grant` (the human must grant `voice:modules.call`).
2. Help: point the human to `Setup` in `MODULE.md`. Installing the recogniser, granting and enabling are theirs.
3. Talking: on the module's page in the web panel, by the human.
4. Boundaries: do not send sentences through this module. They count as the human's own, and you are refused (`ASSERTIONS.md`).
