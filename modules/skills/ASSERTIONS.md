# Skills — assertions
> Deterministic invariants that gate every action.

- Invariant: the module never writes, renames or deletes anything, in no source and not in its own data directory; check: `tests/skills.sh` compares the sources before and after.
- Invariant: `read` gives the bytes of the file unchanged, and `sha256` is over exactly these bytes; check: `tests/skills.sh` compares them with `cmp`.
- Precondition: a key names a source from the config and one plain folder in it; `..`, slashes and hidden names after the source exit 2 before any file is opened. A bare name is only compared with the names in the list, never used as a path; an unknown one exits 3.
- Precondition: a symbolic link, a file that is not regular or one above `limits.skill_bytes` is never served; `read` exits 6.
- Invariant: a broken skill or an unreadable source is reported in the answer of `list`, which still exits 0 with all others.
- Invariant: the status of a module comes from the core alone; without its answer it is `unknown`, never a guess.
- Invariant: the text of a skill reaches the page as a text node and never the event log (`log_stdout` is false).
- Invariant: every answer stays below the core's output limit of 1 MiB, whatever the files hold, and a page of `list` that names a `next` holds at least one skill.
- Fallback: on failure the answer names a code from the closed list in `MODULE.md`; nothing changed.
