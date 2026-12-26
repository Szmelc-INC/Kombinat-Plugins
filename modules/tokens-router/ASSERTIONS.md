# Tokens router — assertions
> Deterministic invariants that gate every action.

- Invariant: every agent has access `read`, tier `read` and a description beginning with "Shares prompts with third parties."; a request carries no tools.
- Invariant: a key is never an argument, an output, an event or part of an error; check: `tests/tokens-router.sh` looks for each test key in all of them.
- Precondition: a key file is `secrets/tokens-router` or `secrets/tokens-router-NAME`, readable by its owner only; the core's tokens in the same directory are refused.
- Precondition: a request goes to `https`, or to `http` on this machine; redirects and proxies are refused.
- Invariant: `fleet-agents` asks no network and no other module.
- Invariant: the agents have the kind `test`, so the dispatcher never chooses them unless somebody names them.
- Precondition: `install`, `uninstall`, `provider`, `key` and `logs` are refused with exit 7 through the core; `install` and `uninstall` also need a word typed at a terminal.
- Precondition: `install` changes nothing when a service, directory, unit, listener or key that this module did not make is in the way (exit 4).
- Precondition: nothing is built unless the download is the pinned commit and every package in its lock file has a checksum.
- Invariant: `uninstall` removes only what carries the module's mark and the key the service gave; data stays.
- Fallback: a provider key the service does not accept is dropped and the service starts as before.
- Precondition: the `router` backend is reached on this machine only (`router.url` is loopback http); its key is optional, and an agent of it with `key_file = ""` runs without one; its key file is never the endpoint's or the public one.
