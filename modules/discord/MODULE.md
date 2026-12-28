# Discord
> Your private Discord server as a channel to Kombinat: what waits for you, failures and finished work go out, a few commands come in, and when you switch it on you can talk to Kombinat there. Version 0.3.0; entrypoints: cli, worker.

## How it works
- The bot (`src/worker/main.go`, standard library only) runs under `kombinat serve`. It connects out to Discord's gateway and REST API; nothing listens on this computer.
- Out: it follows the event log and sends one embed per event listed in `notify.*`. What waits goes to `channels.controls`, failures and finished work to `channels.logs`. At most 24 embeds per look and channel, the rest is counted. The position is kept in `KOMBINAT_DATA/cursor.json` after sending, so a restart may repeat a message but loses none; the first start sends nothing old.
- In: slash commands, used in the controls channel. Every answer to them is visible to you alone.
  - `/kombinat status` — running modules, waiting requests, tasks running, queued and failed.
  - `/kombinat waiting` — requests that wait for a stamp.
  - `/kombinat tasks [state]` — open tasks, or those in one state.
  - `/kombinat add title [state]` — a new task, `idea` (default) or `planned`.
- Why slash commands: they and buttons reach a bot without any gateway intent. Without the chat the bot never sees anybody's messages.
- Chat (`chat.enabled`, off by default): the plugin `assistant` answers plain sentences, this module carries them.
  - Write to it: mention the bot itself (not its role) in the controls channel, or send it a direct message. Without a mention nothing in a channel is for the bot. Answers in the channel are visible to everyone who can read it, unlike the answers to slash commands.
  - Discord shows that the bot is writing until the answer comes; one sentence at a time per conversation. An answer fills at most three messages, the rest is in the panel. The conversation's name for the assistant is `discord:CHANNEL`.
  - What would change something comes as a proposal with Confirm and Reject. The buttons work once, for the user who asked, on that one message, until the assistant's own time limit, also after a restart, and Confirm carries the digest of the shown text. A text that Discord would not show exactly, that is too long or holds a path or a secret shape can only be rejected here.
  - Whether the bot may confirm is decided in the `gates.confirm_actors` of `assistant`; by default it may not, and a press says that you must confirm in the panel. Whoever gets into your Discord account can write to the assistant, and confirm when you allowed it.
  - After a restart the bot goes on waiting for an answer. A sentence the assistant had not taken yet is lost, and the bot says so.
  - Intents: with the chat on, the bot asks for server messages and direct messages. Neither is privileged. Without the privileged Message Content intent Discord sends the text only of messages that mention the bot and of direct messages; the others arrive empty and are dropped.
- Who: every command, button and form must come from a user id in `owner.ids`, in the configured server and in the controls channel; sentences for the assistant and their buttons also in a direct message with the bot. Bots and webhooks are never heard. Everyone else is ignored without an answer; the log gets `discord.ignored` with their id at most once an hour.
- What leaves the computer: event names, states, numbers, agent and module names, and with `share.titles` the titles of requests and tasks. In titles, secret shapes and absolute paths are masked; masking knows common shapes, not every secret, and a title may repeat the start of a prompt. Summaries, errors, prompts, answers and details are never part of a notification. With the chat on, your sentences, the answers and the proposals with their titles and details go through Discord too, whatever `share.titles` says, and stay in its channel until you delete them; the assistant gives your sentence to its model. Answers are masked the same way; what you type yourself is not. Foreign text stands in inline code and every message has empty `allowed_mentions`, so nothing in it pings, links or formats.
- Approving from Discord is off by default (`approve.tiers = []`). The approvals module (0.2.0 or newer) takes stamps only from the actors of its `gates.human_actors`, which does not list this module by default, so approving takes two decisions of yours. Each stamp there keeps the actor `module:discord`, `by` `discord` and the Discord user id as `user`; `discord.stamped` has the id too. When a tier is listed:
  - its requests get a Review button. Only pressing it sends the full text of that one request, shown to you alone.
  - Approve and Reject (with a reason) work once, for the user who pressed Review, on that one message, for `approve.window_seconds`, and carry the digest of the shown text: if the request is another one by then, the stamp fails. A restart ends all open reviews.
  - A text that is too long to show whole, that Discord would not show exactly (code fences, invisible characters) or that looks like it holds a secret is not sent and gets no buttons: decide on the computer.
- Requests in other modules with a gate for human actors (proposals, for example) can be announced, not decided: a call from this module is `module:discord`, not a human.
- Connection: heartbeats, resume after a drop, a new session when Discord ends the old one, growing pauses between tries, and a stop well before the daily connection limit. Rate limits are waited out. A message Discord refuses (a missing permission, for example) is dropped and shown in `status`.
- The bot does not exit when something is missing or Discord refuses it, so the core does not restart it again and again: it waits and says why in `status`. The log hears of a problem once, when it appears or changes, also across restarts of the core (`KOMBINAT_DATA/problem.json` keeps what the log knows); the next `discord.online` ends it and names it in `solved`. A refused token is tried again only when the token file changes.
- Token: only in `secrets/discord_bot_token` at the Kombinat root, a plain file with mode 0600. It is sent to Discord alone: `discord.api_url` accepts only Discord's address or a loopback one (tests), gateways only under `discord.gg`, and redirects are not followed. It never enters config, arguments, events or logs.
- Events: `discord.online` (once a start, and when a problem ends; then with `solved`), `discord.problem` (state, problem; once per problem), `discord.command` (command, user), `discord.stamped` (approval, verdict, tier, digest, user), `discord.ignored` (user, what matched), `discord.chat` (user, turn, direct), `discord.decided` (action, verdict, state, digest, user). They never hold a sentence or an answer.
- Commands (`kombinat module run discord -- [--json] COMMAND`): `status`, `check` (settings and token file; sends nothing), `config`. Exit codes: 0 ok, 1 internal, 2 usage, 5 config.
- Limits of 0.3.0: one server; no tickets, no editing of tasks; the config is read when the bot starts; Discord must be reachable directly (no proxy). Messages sent while the bot is away are not read later. Tickets and a sink for the notifications module are for a later version.
- Tests: `tests/discord.sh` against a stand-in for Discord on 127.0.0.1 (`tests/fake`), and `go test ./...`. They never contact Discord.

## Configuration
- `enabled` (boolean, default `false`) — whether the module is on before any `kombinat module enable` or `disable` ran.
- `discord.guild_id` (string, default `""`) — the id of your server. Ids are digits in quotes.
- `discord.api_url` (string, default `"https://discord.com/api/v10"`) — only this value, or an `http` loopback address for tests.
- `owner.ids` (array of strings, default `[]`) — the Discord user ids that count as you.
- `channels.controls` (string, default `""`) — the channel for commands and for what waits.
- `channels.logs` (string, default `""`) — the channel for failures and finished work; `""` = not sent.
- `notify.waiting` (array of event actions, default `["approvals.request"]`) — sent to the controls channel; requests approved by policy at once are left out.
- `notify.failures` (array, default `["worker.failed", "proposals.run.failed", "core.module.worker.exit"]`) — sent to the logs channel.
- `notify.finished` (array, default `["worker.done"]`) — sent to the logs channel. `discord.*` and `core.module.run` are refused in all three lists. The worker's jobs that only answer the chat are never announced; work the assistant hands to an agent is.
- `notify.max_age_minutes` (integer 0–10080, default `60`) — older events are only counted after a pause; `0` = no limit.
- `share.titles` (boolean, default `true`) — `false` sends numbers and states only.
- `chat.enabled` (boolean, default `false`) — talk to the module `assistant` by mentioning the bot or in a direct message.
- `approve.tiers` (array of `read`, `write`, `exec`, default `[]`) — requests you may approve or reject from Discord.
- `approve.window_seconds` (integer 30–840, default `300`) — how long the buttons of one review work.
- `output.locale` (`"en"` or `"pl"`, default `"en"`) — the language of the bot.

An invalid value keeps the bot from connecting; `check` and `status` name the key.

## Setup
1. Make a Discord server only for you, with two text channels, for example `controls` and `logs`. Do not invite others.
2. Open <https://discord.com/developers/applications>, press New Application and give it a name.
3. Installation: set Install Link to None. Bot: turn Public Bot off, and leave all Privileged Gateway Intents off. General Information: leave Interactions Endpoint URL empty, and copy the Application ID.
4. Bot: press Reset Token and copy the token. In a terminal, in the Kombinat root (the paste stays invisible; end with Enter):
   `(umask 077; read -rs t; printf '%s\n' "$t" > secrets/discord_bot_token)`
   Whoever has this token is your bot: never paste it anywhere else. If it leaks, press Reset Token again.
5. Invite the bot: open `https://discord.com/oauth2/authorize?client_id=APPLICATION_ID&scope=bot+applications.commands&permissions=19456` with your Application ID in it and pick your server. The number stands for View Channels, Send Messages and Embed Links; the bot needs nothing more, also for the chat. If the channels are private, add the bot to both.
6. In Discord's settings turn on Developer Mode (Advanced). Now a right click offers Copy ID: take the ids of the server, both channels and yourself.
7. Write them to `config/discord.local.toml`:

   ```toml
   [discord]
   guild_id = "SERVER"
   [owner]
   ids = ["YOU"]
   [channels]
   controls = "CONTROLS"
   logs = "LOGS"
   ```

8. Grants: add `"discord:*"` to `modules.grants` in `config/core.local.toml` (repeat the entries of `config/core.toml`: lists are replaced, not merged) and restart the core. `worker` keeps the bot running, `events.read` lets it follow the log, `modules.call` lets it ask approvals and tasks.
9. `kombinat module run discord -- check`, then `kombinat module enable discord`.
- Verify: `kombinat module run discord -- status` says `online`, and `/kombinat status` in the controls channel answers. If it does not, look at `kombinat log --action discord`: `discord.ignored` shows which id does not match.
- After a change of the config: `kombinat module stop discord`, wait two seconds (the core looks once a second), then `kombinat module start discord`.
- Prerequisites: Go to build. The modules `approvals`, `tasks` and `assistant` are optional: without them the bot says that they do not answer.
- Phone notifications: the bot never pings, so set the controls channel to notify for all messages.
- To talk to Kombinat from Discord: set up and enable the plugin `assistant` first (its MODULE.md), then add to `config/discord.local.toml`

  ```toml
  [chat]
  enabled = true
  ```

  and stop and start the bot as above. To confirm its proposals there too, in `config/assistant.local.toml`: `[gates]` with `confirm_actors = ["cli", "web", "tui", "module:discord"]`. No new grant, permission or privileged intent is needed. For direct messages Discord must allow messages from members of your server (Privacy Settings of the server).
- To approve from Discord, add `[approve]` with `tiers = ["write"]`, for example. Then let this module stamp, in `config/approvals.local.toml`: `[gates]` with `human_actors = ["cli", "web", "tui", "module:discord"]`. Without that a press says that the bot may not stamp, and the request keeps waiting. Think first: whoever gets into your Discord account can then approve that tier, so protect the account with two-factor login, and `exec` lets agents run programs on this computer.

## Agent setup
You may run `status` and `check` to tell the human what the bot does. Never read or ask for the token, never change `owner.ids`, `chat.enabled`, `approve.tiers` or the grants, and never try to press buttons, stamp a request or confirm a proposal through Discord: those belong to the human. Tasks added from Discord are data like any other task. `ASSERTIONS.md` lists the invariants.
