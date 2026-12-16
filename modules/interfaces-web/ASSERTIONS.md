# Web interface — assertions
> Deterministic invariants that gate every state-changing action (`AGENTS.md`, The one law). An action that fails an assertion is rejected, logged as an event, and the core stays up.

- Precondition: every `/api/`, `/boot`, `/doc/` and `/logout` request is rejected with 401 unless it carries a live session in the `Authorization` header, and with 503 unless the module runs.
- Precondition: a request with a foreign `Host` or `Origin` is rejected with 403, and a state change without JSON with 415; check: `curl -s -o /dev/null -w '%{http_code}' -H 'Host: evil.example' http://127.0.0.1:2140/` prints `403`.
- Precondition: a login code works once and only within `server.login_seconds`.
- Invariant: the server binds 127.0.0.1 only; check: `ss -ltn` shows no other address for `server.port`.
- Invariant: the core token is never in an answer to the browser, and no session or code is stored in plain text; check: `tests/interfaces-web.sh`.
- Invariant: only the listed core routes are forwarded, and only `ui/page.js`, `ui/page.css` and language packs of running modules are served; `MODULE.md` of installed modules goes to sessions as text.
- Invariant: module output and event text reach the page only as text, never as HTML.
- Fallback: on assertion failure — the request is answered with an error and nothing reaches the core; with the core gone the page says so and keeps its last data.
