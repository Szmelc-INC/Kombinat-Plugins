---
name: dispatcher
description: Pick the agent for a job and queue it with a retry on another agent, or explain who would get some work and why. Use when asked which agent should do something, why a job went to a given agent, why work waits, or to hand work to "the best agent available" instead of a named one.
license: MIT
---

# Dispatcher — agent capability
> One capability: handing work to the agent that fits it now, with every part of the choice shown.

1. Ask who would get it: `kombinat module run dispatcher -- --json pick --hint research --size M` (or `--role ROLE --complexity 1-5 --needs none|read`); `pick.reason` sums it up and `pick.candidates` gives every entry's score parts or the reason it was skipped. Exit 4 means nobody can take it now; the message says why.
2. Queue it: `-- --json enqueue auto --stdin --title "…" --hint research` with the work order on stdin. The answer's `id` is the dispatch's and stays the same across retries; `state` reads like a worker job (`queued` while it waits for an agent).
3. Follow: `-- --json show ID` reads the job, retries a failed one on another agent and sends a waiting one; the attempt's `job` is the worker job (`kombinat module run worker -- --json show JOB`).
4. Boundaries: `ASSERTIONS.md`. Work that changes files needs `--dir PATH` (exit 4 without it), which only the human or an actor of `gates.dir_actors` gives (exit 7 otherwise), and its job waits for the human's stamp; `cancel` is yours only for dispatches you queued; config, tiers and the catalog are the human's.
