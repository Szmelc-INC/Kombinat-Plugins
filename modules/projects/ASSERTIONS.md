# Projects — assertions
> Deterministic invariants that gate every action.

- Precondition: `confirm`, `reject`, `remove` and a `set` with `confirm` need an actor in `gates.human_actors` (exit 7).
- Precondition: a decision that carries a stamp is refused when the proposal has changed since (exit 6).
- Invariant: `set` without `confirm` changes the proposal only; `match` and `rules` read confirmed cards only.
- Invariant: `rules` says `excluded` for a directory in a closed folder of any confirmed project, also through links, and without telling capitals apart on Windows drives.
- Invariant: when the projects cannot be read, `match` and `rules` fail; they never answer "no project".
- Invariant: the text for an order has at most 3000 bytes and always holds every ban and every closed folder; a card where they do not fit is refused.
- Invariant: the text for an order never holds the next step or a proposal, which any agent may write.
- Invariant: a closed folder lies in a folder of its project; no two confirmed projects have the same folder; a whole disk is no project folder.
- Invariant: every word of a card is one line without control and bidirectional characters.
- Invariant: events hold the project's name and never a word of its card; files have mode 0600.
- Invariant: this module never reads, writes or removes anything in a project's folders.
