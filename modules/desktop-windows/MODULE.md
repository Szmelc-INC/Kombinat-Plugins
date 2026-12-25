# Kombinat for Windows
> The Windows program for a Kombinat that lives in WSL: the panel in its own window, a tray icon, a desktop widget, and WSL that lives as long as the program. Version 0.1.0; entrypoint: cli.

## How it works
- `install` copies `windows/` to `%LOCALAPPDATA%\KombinatDesktop`, writes there which distribution and directory Kombinat is in, and opens `install.ps1` in its own window. That makes a Python environment, installs the pinned `pywebview`, `pystray` and `pillow` from PyPI, draws the icon, puts `Kombinat` in the Start Menu and starts it. Running it again updates the files and keeps the settings.
- Window: the panel of `interfaces-web` in WebView2. The program finds the addresses in `var/run/api.json` and in the panel's own `ui.json`. The window keeps its login; when it has none, the program makes one one-time link for itself. The X hides the window.
- Tray icon: full red = something waits for the human, light outline = work, grey = quiet, plain outline = Kombinat does not answer. The menu opens the panel, shows the widget, turns the start with Windows on and off (off by default) and quits.
- Widget (off until the human turns it on): a thin bar over every window. The mouse passes through it; resting on it unfolds the sessions; while Ctrl is held it can be dragged, opens the panel or hides.
- State: the program reads the event log every few seconds, which leaves no trace, and asks `sessions` and `approvals` only after news or every five minutes, because every module run is an event. Without these modules it still opens the panel.
- WSL: a hidden `sleep` keeps WSL up while the program runs. Quit first asks for work in WSL: running jobs of `worker`, and live sessions in WSL that work or wait for the human. While there is some, only the icon stays, and the program closes when it ends; `Quit now` does not wait. Then the program lets go of WSL, which stops by itself after about a minute unless something else uses it. The program never runs `wsl --shutdown`.
- Token: `secrets/token-desktop` (actor `desktop`), else `secrets/api_token`, read through `wsl.exe` and kept in memory only; the pages and the logs never get it.
- Events: `desktop-windows.install`, `desktop-windows.uninstall`. Exit codes: 0 done, 1 failed, 2 usage, 3 not installed, 6 no Windows here, 7 human only.
- Not here: desktop notifications (`notifications` sends them, also without this program).

## Configuration
- `enabled` (boolean, default `false`) — whether the module is on before any `kombinat module enable` or `disable` ran.
- `windows.powershell` (string) — Windows PowerShell as WSL sees it.
- `gates.human_actors` (array, default `["cli", "web", "tui"]`) — who may install and uninstall.

## Settings of the program
`%LOCALAPPDATA%\KombinatDesktop\settings.json`, read when the program starts:
- `distro`, `root` — written by `install`.
- `wsl_with_app` (default `true`) — hold WSL while the program runs; `false` when something else keeps it up.
- `poll_seconds` (default `3`), `refresh_seconds` (default `300`) — how often it looks at the event log, and at the modules without news.
- `widget` — `visible`, `x`, `y`.

## Setup
- Prerequisites: Windows 10 or 11 with WSL 2 and WebView2 (part of Windows 11), Python 3.10 or newer on Windows, `interfaces-web` running as a user service; `sessions` and `approvals` for the state, `worker` for the jobs.
- Optional own actor: `(umask 077; openssl rand -hex 32 > secrets/token-desktop)`, then restart the core.
- Enable and install: `kombinat module enable desktop-windows`, then `kombinat module run desktop-windows -- install`.
- Verify: `kombinat module run desktop-windows -- status` says `setup: ready`, and `Kombinat` is in the Start Menu.

## Agent setup
You may run `status`. Install or uninstall only when the human asks for it: both change Windows, and `install` downloads packages. Never read `KombinatDesktop\webview`: it holds the login of the window. `ASSERTIONS.md` lists the invariants.
