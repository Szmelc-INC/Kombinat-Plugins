# Capabilities
> One table of what each agent of the fleet can do and where that is known from, and one question for other modules: may AGENT do CAPABILITY. What nobody registered is refused. Version 0.2.0; entrypoints: cli.

## How it works
- It answers and forces nothing. No module has to ask, a "no" stops nobody who does not, and today no other module asks by itself: the gates that do stop an agent are the adapters' flags, the worker's tiers and the human's stamps. It cannot tell which agent asks either; it answers about the agent named.
- It keeps nothing. Every run reads the fleet (`show` or `agents --all`, and `probes`) and the names of the worker's tool sets anew over the module bus. It never starts a probe, but reading `probes` lets the fleet settle its pending ones.
- Capabilities, and who registers them:
  - `run` — the fleet, when the agent's program is found here.
  - `files.read`, `files.write`, `commands`, `network` — the fleet: yes for a driver agent with full access. With read access `files.write` is a no and the rest is unknown, because drivers differ there and the fleet does not say how. With the access `look` (reading tools only) the fleet says it all: `files.read` is a yes with `read_dirs`, for those folders alone, `network` is a yes when its web is on, meaning web search and pages and not this computer (so a network probe of the fleet, which asks this computer, answers no and contradicts it: do not run one on such an agent), and `files.write`, `commands` and `tools:SET` are a no. An agent with a command of its own goes by its tier: `files.write` is a no at `read` and a yes above, `commands` is a yes at `exec`, the rest is unknown.
  - `private` (it may be given private text) — the fleet's `shares_prompts`: `false` is a yes, `true` a no, a missing field unknown.
  - `model:VALUE`, `effort:VALUE` — the fleet: yes for the agent's own value and those of its `models` and `efforts`, no for any other.
  - `tools:SET` — a no when the worker has no such set; otherwise unknown until you register it, because no module publishes which agents take MCP servers.
  - `conversation` (a later job can go on with it) — you, for the same reason.
  - any other name you put in `register.allow`, for example `mail.send`. Only `tools`, `model`, `effort` and such names of your own take a `:VALUE`.
- States: `declared` (somebody registered a yes or a no), `verified` (the newest probe agrees), `contradicted` (a probe, or your `allow`, says otherwise), `unknown` (nobody registered it). The answer is yes only for a registered yes that nothing contradicts; unknown is never a yes. A probe alone registers nothing: an agent seen writing files without being registered for it stays refused.
- Probes: the fleet's answer check speaks about `run`, and from fleet 0.5.0 on its write check about `files.write` and its network check about `network`. The newest one with a clear verdict counts; pending, cancelled, undecided and unfamiliar ones say nothing. A yes loses its weight after `probes.max_age_days`, a no stays until a newer yes. A no means that the agent did not do it when asked, also when it only hit its limit: `kombinat module run fleet -- probe NAME` asks again. The network check is a request to this machine, not to the internet.
- Your words: `register.allow` fills in only what is unknown, so it cannot lift a no of the fleet, the worker or a probe (the state is then `contradicted`); `register.deny` beats everything; `require.verified` names capabilities for which a declaration is not enough.
- When something cannot be read: without the fleet there is no answer (exit 1); without its probes `run`, `files.write` and `network` are refused, because one of them may say no; without the worker `tools:SET` is unknown.
- Commands (`kombinat module run capabilities -- [--json] COMMAND`): `table [AGENT]`, `may AGENT CAPABILITY`, `config`. `may` exits 0 for yes and 7 for no, and prints the answer both times, so a caller that goes on only after 0 is right. The core's log shows the run of a no as `failed` with exit code 7; that is the answer, not a fault. Exit codes: 0 ok, 1 internal, 2 usage, 3 not found (`table`), 5 config, 7 refused.
- `may --json`: `{agent, capability, may, state, registered, by, proof, why}`; `registered` is true, false or null, `by` is `fleet`, `worker`, `config` or empty, `proof` is `{probe, verdict, can, at}` or null. `table --json`: `{agents: [{agent, source, driver, tier, capabilities: [...]}], problems}`. `why` is in English in every language.
- Events: `capabilities.refused` (subject `agent/NAME`; payload: agent, capability, state, why, asked_by) for each no of `may`; `asked_by` is the module or person that asked. A yes and the table emit nothing.
- Asking from a module (grant `modules.call`): run `capabilities`, entrypoint `cli`, args `["--json", "may", AGENT, CAPABILITY]`, and go on only when `exit_code` is 0.
- Limits of 0.2.0: the question names no directory, host or time, so a yes to `files.write` says nothing about where; tiers, stamps, allowance and who may pick a tool set stay with the worker and the fleet; a probe's verdict is kept under the agent's name, so probe again after you change what the name stands for; one question uses three nested module calls while a probe is pending (caller, fleet, worker), which is the core's limit, so ask from the first module of a chain. There is no page: the table is a command.
- Tests: `tests/capabilities.sh` and the Go tests in `src/cli`.

## Configuration
- `enabled` (boolean, default `false`) — whether the module is on before any `kombinat module enable` or `disable` ran.
- `register.allow` (array of `"WHO=CAPABILITY"`, default `[]`) — what you register where nobody else says anything. WHO is an agent, `driver:NAME` (every agent of that fleet driver) or `*`; a bare `tools` stands for every set.
- `register.deny` (array of `"WHO=CAPABILITY"`, default `[]`) — what you refuse, whatever else is said; a bare `tools`, `model` or `effort` stands for all of its values.
- `require.verified` (array of capabilities, default `[]`) — only a probe's yes counts for these. Only `run`, `files.write` and `network` have probes; any other name here is always refused.
- `probes.max_age_days` (integer 0–3650, default `30`) — how long a probe's yes verifies; 0 = always.
- `modules.fleet` (module name, default `fleet`), `modules.worker` (module name, default `worker`; `""` = do not ask, `tools:SET` is then unknown).

An invalid value stops every command with exit code 5 and a message naming the key.

## Setup
- Prerequisites: Go to build; the `fleet` module enabled; the `worker` module for `tools:SET`.
- Grants: add `"capabilities:*"` to `modules.grants` in `config/core.local.toml` (repeat the entries of `config/core.toml`: lists are replaced, not merged) and restart the core. `modules.call` reaches the fleet and the worker.
- What the fleet does not publish, in `config/capabilities.local.toml`. The fleet's `claude` driver is the one that takes MCP servers and continues conversations today:

  ```toml
  [register]
  allow = ["driver:claude=conversation", "driver:claude=tools"]
  ```
- Enable: `kombinat module enable capabilities`.
- Verify: `kombinat module run capabilities -- table` lists the fleet's agents, and `kombinat module run capabilities -- may echo files.write` answers `no` with exit code 7.
- Standalone: `go run ./src/cli config` works without the core; every question needs the bus.

## Agent setup
Before you hand an agent work that needs more than an answer, ask `may AGENT CAPABILITY` and go on only with exit code 0. Take a no as final: do not reword it, do not pick a stronger agent to get around it, and tell the human what was missing. A yes is no permission to skip the worker's gate or a stamp. You cannot register anything: the registry is the human's config. `ASSERTIONS.md` lists the invariants.
