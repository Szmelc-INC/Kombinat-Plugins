# Review — assertions
> Deterministic invariants that gate every action.

- Precondition: `decide`, `undo`, `mark`, `unmark`, `draft`, `tick`, `sent` and `upload` answer only the actors in `gates.human_actors` (exit 7), before an item is read.
- Precondition: a picture is kept only when its first bytes are PNG, JPEG or WebP, its size is readable, and it is within `pictures.max_mb` and 50 million pixels; a refused one leaves no file.
- Precondition: `fix` needs a remark or a mark, and every mark a remark or a reference picture.
- Invariant: a mark lies inside its picture (`x`, `y`, `x+w`, `y+h` from 0 to 1) and counts from the picture, not from the space around it.
- Invariant: one project, kind and title waits at most once; a new version keeps the number and raises `round`.
- Invariant: remarks the human is still writing are never overwritten by an agent; a new version is refused until the decision.
- Invariant: waiting items and open corrections are never dropped to make room; numbers are never used twice.
- Invariant: a file name in a request is one of the item's own (`before-`, `after-`, `ref-`, `marked-`); no request reads another path, except the pictures `submit` names.
- Invariant: titles, remarks, answers and paths never enter the event log (`log_stdout` is false); every kept file has mode 0600.
- Invariant: control and bidirectional characters are dropped from every text; the page writes no HTML.
- Fallback: when a correction cannot go on with its job, it stays in `answers`; when a picture cannot be drawn on, the coordinates go alone.
