---
name: assertions
description: Check with plain code whether something about this computer holds, such as a file that must exist and match, valid JSON, a clean git tree, a new commit or an answering local port. Use before or after work whose result can be told without a model.
license: MIT
---

# Assertions — agent capability
> One capability: ask whether a named assertion holds. Naming them is the human's.

1. Look: `kombinat module run assertions -- --json list`; `needs_dir` says whether to give a directory.
2. Check: `kombinat module run assertions -- --json check NAME --dir /abs/path`; read `data.verdict` and `data.evidence`.
3. `true` holds, `false` does not, `unknown` could not be told and never counts as passed: report it with its reason.
4. In a workflow draft, a step `{"id": "post", "kind": "check", "assert": {"kind": "json", "path": "out.json"}}` makes it a condition; the human sees it before the start.
5. Boundaries: commands and assertions declared on the spot answer `forbidden` to agents; do not ask another way. Never word a check so that it passes without the work (`ASSERTIONS.md`).
