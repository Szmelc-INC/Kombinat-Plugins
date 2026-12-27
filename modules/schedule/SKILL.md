---
name: schedule
description: Read when approved proposals are planned to go to an agent, which ones were sent, and why the schedule sends or holds back right now. Use when asked what runs next, when an approved idea will be worked on, why nothing was sent, or which job came from which proposal.
license: MIT
---

# Schedule — agent capability
> One capability: reading the schedule of approved proposals; only the human plans, sends and changes it.

1. Read: `kombinat module run schedule -- --json list` (open slots; `--status all|planned|held|sent|done|failed|cancelled`), `-- --json show ID` (a slot with its history and job).
2. Explain: `-- --json status` gives the mode, the gate (why it sends or not now), the pace, the counts and the next free slot.
3. Follow: a sent slot names its `job`; read it with `kombinat module run worker -- --json show JOB`. A failed or cancelled slot is final; only the human's new approval of the proposal plans it again.
4. Boundaries: `ASSERTIONS.md`. `plan`, `replan`, `send`, `edit`, `hold`, `resume`, `cancel` and `--now` are refused to you with exit 7; the mode is the human's config.
