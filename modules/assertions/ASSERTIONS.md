# Assertions — assertions
> Deterministic invariants that gate every action.

- Invariant: a verdict is `true`, `false` or `unknown`; whatever cannot be looked at whole is `unknown`, also with `not`; check: `src/internal/as/as_test.go`.
- Invariant: a command runs only from the config's argv, without a shell and without a word of the request in it; a request that carries one exits 7.
- Precondition: only `gates.human_actors` and `gates.step_actors` declare an assertion or run a named command; only `gates.human_actors` read the config.
- Precondition: the directory of a request lies in `paths.roots`; without roots a request sees no files.
- Invariant: no link below a root is followed, and secret names are refused before anything is looked at, so the answer does not say whether they exist.
- Invariant: evidence, events and errors hold no content of a file, no output of a command and no pattern.
- Invariant: git runs only reading commands that start no program named in the repository.
- Invariant: every request ends within 27 seconds, and a command with its children before that.
- Invariant: the module changes nothing beyond what a command of the human does, keeps nothing and stops nothing; a false assertion is an answer, not an error.
- Fallback: a config with a mistake in one assertion refuses every request with exit 5 instead of checking less.
