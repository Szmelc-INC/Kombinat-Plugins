# Discord — assertions
> Deterministic invariants that gate every action.

- Precondition: a command, button or form acts only when its user id is in `owner.ids`, its server is `discord.guild_id` and its channel is `channels.controls`, or it is a button of the chat in a direct message with the bot; anything else causes no request to Discord and no call to a module.
- Precondition: nothing happens before Discord accepted the first answer to an interaction, so a repeated or late one acts at most once.
- Precondition: a stamp needs a tier in `approve.tiers`, a review that is not used, not expired and shown to the same user on the same message, the digest of the text that was shown, and `module:discord` in the `gates.human_actors` of approvals; it carries the id of the user who pressed.
- Precondition: a sentence reaches the assistant only with `chat.enabled`, from a person in `owner.ids`, who mentions the bot in `channels.controls` or writes to it directly; never from a bot or a webhook.
- Precondition: confirming a proposal needs a button that is not used, not expired and pressed by the same user on the same message, the digest of the shown text, and `module:discord` in the `gates.confirm_actors` of assistant.
- Precondition: Approve and Confirm are offered only for a text shown whole and exactly; otherwise the text of a request is not sent, and a proposal can only be rejected.
- Invariant: the bot token is read from `secrets/discord_bot_token` alone, a plain file with no rights for others, and goes only to Discord's API and gateway; check: `tests/discord.sh` searches data, log and output for it.
- Invariant: every message carries `allowed_mentions` with an empty `parse` and no `content`; check: `tests/fake` refuses any other.
- Invariant: a notification holds only fields of a closed list, never a summary, an error, a prompt, an answer or a detail.
- Invariant: the bot asks for no gateway intents, with `chat.enabled` for server and direct messages only, and never for a privileged one.
- Invariant: no sentence, answer or proposal text is written to the log, an event or a file of this module.
- Fallback: on a missing setting, a missing grant or a refused token the bot stays up without connecting, records `discord.problem` once for the same problem, whatever restarts, and shows the reason in `status`.
