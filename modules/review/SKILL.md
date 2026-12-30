---
name: review
description: Hand finished work to the human to look at, with a picture before and after, or ask the human a question with ready answers, through the Kombinat review module. Use when a piece of work is done, when a decision is needed that only the human can make, or before starting, to read earlier answers and corrections.
license: MIT
---

# Review — agent capability
> One capability: show the human what is done, or ask, and get the answer back.

1. Before work: `kombinat module run review -- answers --project NAME`. These are the human's answers and the corrections still open; one marked as already with an agent is not yours.
2. Hand in: `kombinat module run --stdin review -- --json submit` with JSON on stdin:
   `{"project":"NAME","title":"Light from the window","how":"open the map and stand by the door","checked":["the map opens without errors"],"unseen":["the look with a torch"],"changed":["lamp by the window"],"before":"/abs/before.png","after":"/abs/after.png","next":"publish the map","job":12,"by":"claude"}`.
   Take both pictures from the same camera and in the same size. In a job of the worker, `job` is `$KOMBINAT_JOB`: corrections then come back into this conversation. Paths like `C:\...` work.
3. Be honest: `checked` holds only what a program or you really checked, `unseen` what nobody has looked at. Without a picture say in `how` why, and what to look at instead.
4. Ask: `"kind":"question"`, the question as `title`, why it matters in `how`, and 2 to 4 `options` of `{"label","about"}`, or none.
5. After a correction: look at the picture with the drawn numbers and at the references, correct every place, then submit again with `"replaces": ID` and new pictures.
6. Withdraw what is no longer of use: `kombinat module run review -- withdraw ID`.
7. Boundaries: never run `decide`, `mark`, `unmark` or `undo`: they are the human's (`ASSERTIONS.md`).
