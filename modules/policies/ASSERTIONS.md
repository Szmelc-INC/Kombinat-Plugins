# Policies — assertions
> Deterministic invariants that gate every action.

- Invariant: exit 0 of `check`, `request` and `claim` means "start"; a stamp that is needed exits 8, `never` exits 9, every failure exits something else.
- Invariant: an action that no list names never needs `nothing`, whatever the caller declares and whatever an exception says.
- Invariant: with a broken config `check` answers `stamp`; `request` and `claim` are refused with exit 5.
- Invariant: a declared risk only raises the risk the human wrote.
- Invariant: an exception asks for less only up to its `up_to_risk`, only for the actor it names, and only when the core or a believed caller says who that is; of several, the strictest counts.
- Precondition: a stamp is asked for in the tier `exec`, and one the approvals module gave by itself, or that does not say who gave it, is refused.
- Precondition: a claim succeeds only when action, actor, asker, risk, rule and detail build the very text the human stamped, and once.
- Precondition: `preview` is refused with exit 7 for an actor outside `gates.human_actors`, before the log is read.
- Invariant: the module opens no gate of another module, stamps nothing itself and stores nothing.
