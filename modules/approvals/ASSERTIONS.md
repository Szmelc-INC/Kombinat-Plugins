# Approvals — assertions
> Deterministic invariants that gate every state-changing action (`AGENTS.md`, The one law). An action that fails an assertion is rejected with its exit code, writes no state and emits no event, and the core stays up.

- Precondition: every request is rejected (exit 2) unless `op` is one of `request`, `list`, `show`, `approve`, `reject`, `withdraw`, `claim` and every other field is one that op takes, with its type and size; text holds no control, invisible or bidirectional character, and no caller may use the name `policy`.
- Precondition: `approve` and `reject` are rejected (exit 4) unless the request is `pending`; `approve` is rejected (exit 4) when `by` is the requester and not `stamp.default_by`; `reject` is rejected (exit 2) without a reason while `stamp.reject_needs_reason` is on.
- Precondition: `claim` is rejected (exit 4) unless the request is `approved`, not expired, and `tier` and `digest` equal the stored ones.
- Precondition: `request` is rejected (exit 4) while its requester has `request.max_pending` requests waiting.
- Precondition: every operation is rejected (exit 5) unless the merged config passes validation and `KOMBINAT_DATA` names an existing directory.
- Invariant: one approval is claimed at most once, also under parallel claims; check: `tests/approvals.sh`.
- Invariant: requests and stamps are never edited or deleted; check: `php -r '(new PDO("sqlite:var/modules/approvals/approvals.sqlite"))->exec("DELETE FROM stamps WHERE id = 1");'` fails once a stamp exists.
- Invariant: every change commits in one transaction and is followed by exactly one `approvals.*` event whose subject is `approval/ID`; check: `kombinat --json log --tail 1 | jq -r '.[0].payload.events'` prints `1` after a change.
- Fallback: on assertion failure — the transaction rolls back, the answer carries `ok: false` with the error code and message, and only the core's `core.module.run` records the attempt. A caller that gets no exit code 0 from `claim` does not start.
