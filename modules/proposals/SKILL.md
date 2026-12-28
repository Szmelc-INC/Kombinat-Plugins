---
name: proposals
description: Read and add ideas for work on the proposals list, comment on them, and see what the human approved or rejected and why. Use when asked what to work on next, what the human approved, why an idea was rejected, or to suggest a task, project, improvement or experiment for later.
license: MIT
---

# Proposals — agent capability
> One capability: the proposals list; only the human decides, and only the human or the schedule starts the proposer.

1. Read: `kombinat module run proposals -- --json list` (new ones; `--status approved|rejected|all`, `--category C`, `--grep TEXT`), `-- --json show ID` (fields, original, comments, history).
2. Suggest: `-- --json add "TITLE" --category C --summary "WHAT AND HOW" --why "WHY" --first-step "FIRST STEP" --horizon continue|new --effort S|M|L|XL --impact 1-5 --hint code|research|write|ops|art|human --tag T --source S`. Check `list --status all --grep` first: a repeated idea wastes the human's time.
3. Discuss: `-- comment ID "TEXT"` (or `-` to read the text from stdin).
4. Learn: rejected proposals carry the human's `reason`; read them before suggesting something similar.
5. Boundaries: `ASSERTIONS.md`. `approve`, `reject`, `edit`, `reopen`, `purge`, `pack`, `propose` and `add --project` are refused to you with exit 7 (the project a proposal's work runs in is the human's to set); an approval is the human's alone, and a rejection is final until the human reopens it.
