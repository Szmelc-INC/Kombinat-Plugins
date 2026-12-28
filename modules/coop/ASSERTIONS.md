# Co-op — assertions
> Deterministic invariants that gate every action.

- Precondition: with the defaults no port is open, no connection is made and no peer exists; `listen.address` must be one IP address and never `0.0.0.0` or `::`.
- Precondition: an item is taken only over TLS 1.3 from a key that is paired at that moment; the key is checked for every connection and again when the item is written.
- Precondition: `card`, `pair`, `address`, `allow`, `remove`, `seen` and `sync` are refused with exit 7 for an actor outside `gates.human_actors`; `send`, `goal-add` and `goal-set` also accept `gates.send_actors`; `messages` and `goals` also accept others when the peer's `my_agents_read` is on.
- Invariant: nothing a peer sends is run, or written anywhere but its own file `peers/FINGERPRINT.json`; it sets no name, address, permission or config.
- Invariant: a text of a message or goal never enters the event log or a notification.
- Invariant: an item number at or below the last one taken from a peer stores nothing.
- Invariant: an item not plainly marked as a human's counts and shows as an agent's.
- Invariant: only an answer from the pinned key marks an item `delivered` or `refused`; everything else leaves it waiting.
- Fallback: a peer that cannot be reached costs a problem on its own line; other peers and the port go on.
- Check: `tests/coop.sh` (two instances with their own cores on loopback) and `src/internal/co/co_test.go` (wrong key, recorded traffic, size, rate, removal).
