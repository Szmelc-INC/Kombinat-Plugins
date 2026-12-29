---
name: backup
description: See when this Kombinat was last backed up and whether a copy is whole. Use when asked about backups, the last copy, where copies are, or how to restore Kombinat after a crash.
license: MIT
---

# Backup — agent capability
> One capability: tell how the copies are doing.

1. State: `kombinat module run backup -- --json status`; report `last.at`, `target.dir` and `failed`. `daily.worker` false means that no daily copy runs. `target.inside` true means that the copies share the disk with Kombinat: say so.
2. Is it whole: `kombinat module run backup -- --json check [NAME]`; `good` false means that another copy must be used.
3. Boundaries: only the human starts a copy (`now` answers `forbidden`) and only the human restores, with the steps in `MODULE.md`, part Restoring. Never touch or read the files of a copy (`ASSERTIONS.md`).
