# Fleet
> The agent registry: which agents exist, the exact command each one runs as, whether it can run here, whether it answers, what it did and costs, and who works now. Version 0.2.0; entrypoints: cli.

## How it works
- Registry: three sources merged by name, the first one winning: the `[[agents]]` of this module's config, the agents the modules in `sources.modules` ship, and the agents `scan --write` kept in `KOMBINAT_DATA/discovered.json`. Names in `registry.disabled` are left out; a shadowed or invalid entry is a warning, never an error.
- Agents: `name`, `description`, `kind` (`test`, `local`, `api`, `harness`), `driver` or `command`, `model`, `effort`, `access`, `tier`, `timeout_seconds`, `pass_env`, `pool`, `models` and `efforts` (the values a job may pick instead of `model` and `effort`, driver agents only). Each one is published with the worker's fields: `command` (the argv the worker runs), `adapter` (its pool, the label the worker's `limits.per_adapter` counts), `tier`, `timeout_seconds`, `pass_env`, plus `source`, `found` and, when it cannot run, `missing`.
- Drivers: the adapters in `adapters/` (`echo`, `claude`, `codex`, `gemini`, `ollama`). A driver agent runs as `adapters/DRIVER.sh --access ACCESS [--model M] [--effort E]`; an agent without a driver runs its own `command`. Every adapter keeps one contract: the prompt on stdin, the answer on stdout, a non-zero exit on failure; it checks each flag value again and refuses one that starts with `-`.
- Access: `read` keeps the agent's tools off (claude: no tools and no MCP servers; codex: a read-only sandbox; gemini: plan mode). `full` turns them on; it needs tier `exec`, so every job waits for a human stamp at the worker, and a driver with tools (`claude`, `codex`, `gemini`). A module may not ship a full-access agent.
- Discovery: `scan` looks for the harnesses of `discover.harnesses` on `PATH`, each as `NAME` (read) and `NAME-full` (full, exec), and asks the Ollama server at `discover.ollama_url` (loopback only) for its models, each as `ollama-MODEL`. It changes nothing; `scan --write` replaces the discovered layer, `scan --clear` empties it, and only the actors of `gates.scan_actors` (the humans' interfaces) may run those two; anyone else gets exit 7 before anything is written.
- Module agents: a module listed in `sources.modules` answers `kombinat module run NAME -- --json fleet-agents` with a JSON array of agents in the same shape; the fleet asks it over the module bus each time it builds the registry.
- Probes: `probe NAME` queues `probe.prompt` for the agent through the worker (`worker enqueue`), so the worker's gate, limits and redaction apply; `probes` asks the worker for each pending job and records a verdict: `ready` (the answer holds `probe.expect`), `answered`, `failed`, `cancelled` or still `pending`. The answer is only compared, never printed or kept.
- Statistics: `stats` counts the worker's `worker.*` events of the last `stats.days` per agent: queued, done, failed (abandoned among them), cancelled, success rate (done of done and failed), mean time of a done job, the latest outcome and the latest probe verdict.
- Allowance meter: `meter` counts the jobs queued per pool in the last hour and 24 hours against `meter.caps`, and rests a pool for `meter.cooldown_minutes` after a job of it failed with an error matching `meter.limit_pattern`. A pool is `out` (a cap reached or resting), `low` (`meter.low_ratio` of a cap used) or `ok`. The meter reports; it blocks nothing.
- Who works now: `now` asks the worker for its running, queued and stamp-waiting jobs and groups them per agent.
- Events: `fleet.scanned` (subject `fleet/discovered`; payload: written, agents, count) for `scan --write` and `--clear`; `fleet.probe.requested` (subject `agent/NAME`; payload: probe, agent, job, state, requested_by); `fleet.probe.checked` (payload: probe, agent, job, verdict, error) once per verdict. `agents`, `show`, `scan` without a flag, `stats`, `meter` and `now` emit nothing; `probes` records verdicts and emits their events.
- Commands (`kombinat module run fleet -- [--json] COMMAND`): `agents [--all]`, `show NAME`, `scan [--write | --clear]`, `probe NAME`, `probes [--limit N]`, `stats [--days N]`, `meter`, `now`, `config`. Exit codes: 0 ok, 1 internal, 2 usage, 3 not found, 4 conflict, 5 config, 7 forbidden.
- Mesh: `POST /api/modules/fleet/run` with `{"entrypoint": "cli", "args": ["--json", "agents"]}` behaves the same as the CLI; so does a module's bus call with the `modules.call` grant.
- The worker reads this registry (`DECISIONS.md` 43): a job asks for its agent with `--json show NAME` when it is queued and freezes the command; `worker enqueue --model/--effort` pick from `models` and `efforts`, and `--dir` runs a `full` agent in a directory the human chose.
- Limits of 0.2.0: discovered agents carry no `models` or `efforts`; write them in `config/fleet.local.toml`. The gemini adapter needs a gemini login that works without `GEMINI_API_KEY`, because `pass_env` refuses secret-shaped names. No per-agent API tokens or delegation depth (they need the core: an actor is a token file the core reads), no write or network probes (queue R41), no usage read from a harness's own caches. API backends with keys belong to the tokens router (queue R17).
- Tests: `tests/fleet.sh` (run by `make modules-test`).

## Configuration
- `enabled` (boolean, default `false`) — whether the module is on before any `kombinat module enable` or `disable` ran.
- `registry.disabled` (array of agent names, default `[]`) — agents left out of the registry, whatever their source.
- `registry.adapters_dir` (string, default `""`) — an absolute directory holding the adapters; `""` = the module's own `adapters/`.
- `sources.modules` (array of module names, default `[]`) — modules asked for the agents they ship.
- `discover.harnesses` (array of `claude`, `codex`, `gemini`, default all three) — harnesses `scan` looks for on `PATH`.
- `discover.ollama_url` (string, default `http://127.0.0.1:11434`) — a local Ollama server `scan` asks for models; loopback `http` only, `""` = off.
- `discover.timeout_ms` (integer 100–30000, default `1500`) — how long `scan` waits for that server.
- `probe.prompt` (string 1–2000 bytes, default `Answer with one word: READY.`) — the prompt a probe sends.
- `probe.expect` (string 1–200 bytes, default `READY`) — an answer holding this, in any case, makes the verdict `ready`.
- `probe.keep` (integer 1–10000, default `200`) — probes kept; older ones are dropped.
- `stats.days` (integer 1–365, default `30`) — the window `stats` counts over.
- `stats.max_events` (integer 100–100000, default `5000`) — the most worker events `stats` and `meter` read; the output says when it was cut.
- `meter.caps` (array of `"POOL=PER_HOUR/PER_DAY"`, 0 = no cap, default `[]`) — jobs queued per pool before the meter says `out`.
- `meter.cooldown_minutes` (integer 0–10080, default `30`) — how long a pool rests after a rate-limit failure; 0 = never.
- `meter.limit_pattern` (RE2 pattern, default rate limit, quota, too many requests, usage limit, 429) — a failed job's error that counts as a rate limit.
- `meter.low_ratio` (number in (0, 1], default `0.75`) — the share of a cap used at which a pool is `low`.
- `gates.scan_actors` (array of actor names, default `["cli", "web", "tui"]`) — the actors (`KOMBINAT_ACTOR`) that may `scan --write` or `--clear`; a run by hand without the core counts as the human.
- `agents` (array of tables, default one `echo` agent on the `echo` driver at tier `read`) — each with `name` (kebab-case, unique, required), `description` (≤ 300 bytes), `kind` (`""` = from the driver), `driver` or `command` (exactly one), `model`, `effort`, `access` (`read` or `full`), `tier` (required), `timeout_seconds` (0–86400, 0 = the worker's default), `pass_env` (`PATH`, `KOMBINAT_*` and secret-shaped names refused), `pool` (`""` = the driver or the program's name), `models` and `efforts` (arrays, default `[]`, at most 32 values each, driver agents only, same characters as `model`). A list in `config/fleet.toml` or `config/fleet.local.toml` replaces the default one whole.

An invalid value stops every command with exit code 5 and a message naming the key.

## Setup
- Grants (`module.json` `grants`): `modules.call` reaches the worker (`probe`, `probes`, `now`) and the modules of `sources.modules`; `events.read` reads the worker's events (`stats`, `meter`). The operator grants them in `config/core.toml`: `"fleet:*"`. A grant change needs a server restart.
- Trust: a module of `sources.modules` decides the command and the tier of the agents it ships (never full access), so list only modules you would let run that command anyway.
- Prerequisites: the worker module enabled for probes and `now`; each driver's program on the `PATH` the core runs with (`claude`, `codex`, `gemini` with `jq`, `ollama`).
- Enable: `kombinat module enable fleet`.
- Verify: `kombinat module run fleet -- agents` lists `echo` with `FOUND yes`; `kombinat module run fleet -- scan` lists the harnesses on this machine without keeping them.
- Standalone: from `modules/fleet`, `KOMBINAT_DATA=DIR go run ./src/cli agents` works without the core; module agents, probes, `stats`, `meter` and `now` need the bus.

## Agent setup
You choose agents from the fleet and hand them work through the worker. List agents with `--json agents`, read one with `--json show NAME` (its tier says whether a job waits for a human stamp), see what each one costs with `meter` and who is busy with `now`, check that an agent answers with `probe NAME` and then `probes`. You cannot add, change or enable agents: the registry is the human's config, and only the human's interfaces may keep or clear a scan (`gates.scan_actors`; you get exit 7). Never choose a full-access agent to get around a tier, and never queue work to an `out` pool to burn its allowance. `ASSERTIONS.md` lists the invariants.
