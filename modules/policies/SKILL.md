---
name: policies
description: Ask Kombinat whether an action is allowed before doing it, and what it needs first - nothing, a stamp of the human, or never. Use before sending, publishing, deleting, changing or running something for the human, or when asked which rules apply to an actor.
license: MIT
---

# Policies — agent capability
> One capability: asking first. The rules and the stamps are the human's.

1. Ask: `kombinat module run policies -- --json check ACTION --risk N`. ACTION is a name such as `mail.send`; N is your honest estimate: 0 only looks, 1 changes something, 2 runs something, 3 cannot be taken back or leaves this computer. `policies -- rules` lists the names the human knows.
2. Exit 0 (`start` is true): go on. Exit 9: do not do it, and say which rule forbids it. Exit 8: it needs a stamp. Any other exit, or no answer: ask the human.
3. Stamp: `request ACTION --risk N --detail TEXT` with the exact command, text or change; note `approval.id`, tell the human, and wait. Right before you start: `claim ID ACTION --risk N --detail TEXT` with the same words; start only on exit 0. One claim is good for one start.
4. Boundaries: never pick another name, a lower risk or another actor to get a softer answer, and never stamp. After a rejection do not ask again in other words. "Nothing" here opens no other gate: the worker and the approvals module still ask for what they ask for. Put no secrets in a detail (`ASSERTIONS.md`).
