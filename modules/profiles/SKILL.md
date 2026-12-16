---
name: profiles
description: Switch Kombinat between named bundles of enabled modules and back, save the current set, export or import a profile, and read the human's display name. Use when asked to change mode or setup (work, home, quiet, gaming profile), to undo such a change, or for the user's name.
license: MIT
---

# Profiles — agent capability
> One capability: named sets of modules that are on, switched in one call and undone in one call.

1. Read: `kombinat module run profiles -- --json list`, `-- --json show NAME`, `-- --json whoami`.
2. Switch only when the human asked for that profile: `kombinat module run profiles -- --json switch NAME`; report `changed`, `skipped` and `failed`; `-- back` undoes it.
3. Store: `-- save NAME [--display-name TEXT]` or `-- set NAME MODULE=on|off …`; share with `-- export NAME` and `kombinat module run --stdin profiles -- import < FILE`.
4. Boundaries: protected modules (profiles, control, interfaces, workshop) are never switched; profiles hold names and states only, never secrets (`ASSERTIONS.md`).
