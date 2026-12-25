# Services — assertions
> Deterministic invariants that gate every state-changing action.

- Precondition: `install`, `restart` and `uninstall` are refused with exit 7, before anything is read or written, unless `KOMBINAT_ACTOR` is empty (a run by hand) or in `gates.human_actors`.
- Precondition: `install` is refused with exit 4, and changes nothing, when a unit file with one of the names is not the plugin's, was changed by hand, is a link, belongs to another root, or comes from another directory of systemd.
- Precondition: `install` is refused with exit 4 without `bin/kombinat`, or when the root lies on a Windows disk.
- Precondition: every change is refused with exit 6 unless this user's systemd answers and reads `units.dir`.
- Invariant: `install` never stops or restarts a service, and never starts a second core on a root that one serves already.
- Invariant: a run never stops or restarts a unit itself; it hands that to `systemd-run` one second later; check: `tests/services.sh` reads every call.
- Invariant: only `kombinat.service` and `kombinat-web.service` are ever touched; lingering, `/etc` and WSL are not.
- Invariant: `uninstall` removes only files the plugin wrote, and keeps a copy of one that was changed by hand.
- Fallback: when systemd refuses a new unit, `install` puts the directory back as it was and exits 6 without an event.
