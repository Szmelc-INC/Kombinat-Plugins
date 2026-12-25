# Kombinat for Windows — assertions
> Deterministic invariants that gate every action.

- Precondition: `install` and `uninstall` are refused with exit 7 for an actor outside `gates.human_actors`; check: `tests/desktop-windows.sh`.
- Precondition: without Windows PowerShell and `wslpath` every command but `help` exits 6 and changes nothing.
- Invariant: only `%LOCALAPPDATA%\KombinatDesktop` and shortcuts that point into it are written or removed.
- Invariant: the program talks to 127.0.0.1 only, and the token reaches no page, file or log.
- Invariant: Quit never ends work in WSL that the program knows of, unless the human chose `Quit now`; the program never shuts WSL down.
- Invariant: session titles reach the widget as text, never as HTML.
- Fallback: when Kombinat does not answer, the icon says so, and the program keeps trying.
