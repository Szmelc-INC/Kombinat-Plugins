---
name: desktop-windows
description: Install, check or remove the Windows program of Kombinat (panel window, tray icon, desktop widget) from WSL. Use when the human wants Kombinat as an app on Windows, or when that app does not start.
license: MIT
---

# Kombinat for Windows — agent capability
> One capability: the program on the Windows side.

1. Check: `kombinat module run desktop-windows -- --json status`; `ready` false means the setup failed or still runs, and `setup` says why.
2. Install or update, only when the human asked: `kombinat module run desktop-windows -- install`.
3. Remove, only when the human asked: `kombinat module run desktop-windows -- uninstall`.
4. Boundaries: never read the program's `webview` directory, never stop WSL (`ASSERTIONS.md`).
