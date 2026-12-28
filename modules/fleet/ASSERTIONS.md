# Fleet — assertions
> Deterministic invariants that gate every state-changing action (`AGENTS.md`, The one law).

- Precondition: an agent with `access = "full"` has tier `exec` and the driver `claude`, `codex` or `gemini`; any other combination stops every command with exit 5 naming the agent. A module-shipped full-access agent is refused whole; a module-shipped agent keeps the tier its module declares, so `sources.modules` lists trusted modules only.
- Precondition: an agent has exactly one of `driver` and `command`; `model` and `effort` match `^[A-Za-z0-9][A-Za-z0-9._:/@+-]{0,127}$` and need a driver; `pass_env` holds no `PATH`, `KOMBINAT_*` or secret-shaped name. Each adapter checks its flag values again and exits 2 on one it refuses.
- Invariant: the fleet runs no agent. `probe` queues through the worker over the module bus, so the worker's gate, limits and redaction apply; check: every probe has a `worker.enqueued` event with `requested_by` `module:fleet`.
- Invariant: a probe's answer is only compared with `probe.expect`; no fleet output, file or event carries it.
- Invariant: the registry merges config, then `sources.modules`, then `discovered.json`; the first source wins a name and a shadowed entry is a warning, never a replacement.
- Precondition: `scan --write` and `scan --clear` are refused with exit 7, before anything is written, unless `KOMBINAT_ACTOR` is empty (a run by hand) or in `gates.scan_actors`.
- Invariant: `scan` reads `PATH` and the loopback Ollama URL only; it writes `KOMBINAT_DATA/discovered.json` only with `--write` or `--clear`, and each such write emits one `fleet.scanned`.
- Invariant: `models` and `efforts` hold at most 32 distinct values each, only on driver agents, each matching the adapters' value rule (no leading `-`); an agent that breaks this is refused like any invalid agent.
- Invariant: `stats`, `meter` and `now` only read (worker events and worker lists); the meter blocks nothing.
- Invariant: state files (`discovered.json`, `probes.json`) change only under an exclusive `flock` and are replaced by a rename, mode 0600.
- Fallback: a module of `sources.modules` that fails, answers invalid JSON or ships an invalid agent is skipped with a warning; the rest of the registry stands.
