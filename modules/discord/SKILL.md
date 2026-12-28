---
name: discord
description: Tell whether Kombinat's Discord bot is connected, what is missing in its setup and what the owner did through it. Use when Discord messages do not arrive, commands or sentences get no answer, or the bot is being set up.
license: MIT
---

# Discord — agent capability
> One capability: the state of the bot. Sending messages, stamping requests and confirming proposals are not offered to agents.

1. State: `kombinat module run discord -- --json status`; report `state`, `detail` and `last_error`.
2. Setup: `kombinat module run discord -- --json check` lists what is missing; the steps are in `MODULE.md`, Setup. The human does them.
3. History: `kombinat log --action discord --tail 20`; `discord.ignored` shows which id did not match.
4. Boundaries: never read `secrets/discord_bot_token`, never change who the owner is or what may be approved (`ASSERTIONS.md`).
