# Capabilities — assertions
> Deterministic invariants that gate every action.

- Invariant: `may` exits 0 only when the capability is registered as a yes by the fleet or by `register.allow`, and no probe, no `register.deny` and no other source says otherwise.
- Invariant: an unregistered capability, an agent the fleet does not know, and a name nobody has heard of are refused with exit 7; `unknown` is never a yes.
- Invariant: `register.allow` never turns a no of the fleet, the worker or a probe into a yes.
- Invariant: a probe alone registers nothing, and a verdict or check this module does not know says nothing.
- Invariant: a no of the newest clear probe stands however old it is; a yes older than `probes.max_age_days` verifies nothing.
- Invariant: the module only reads: it calls `show`, `agents` and `probes` of the fleet and `config` of the worker, starts no probe and no job, and keeps no state.
- Invariant: of the worker's config only the names of the tool sets are used; nothing else of it is printed or logged.
- Invariant: every no of `may` is one `capabilities.refused` event.
- Fallback: without the fleet there is no answer (exit 1 or 5, never 0); without its probes `run`, `files.write` and `network` are refused; without the worker `tools:SET` is unknown.
