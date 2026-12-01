---
name: interfaces-web
description: Give the human a login link to the Kombinat web panel, check where the panel runs, and write a page that a module shows in it. Use when asked to open the web UI, WebUI, dashboard or panel, to log in from a browser, or to add a page or tab for a module.
license: MIT
---

# Web interface — agent capability
> One capability per skill: what an agent may ask this module to do, and the exact calls that do it.

1. Link: `kombinat module run interfaces-web -- link` prints a one-time link; hand it to the human who asked.
2. Where: `kombinat module run interfaces-web -- status` prints the address, or exit 1 when the web server has not started.
3. Page for a module: add `ui/page.js` (default export `mount(element, ctx)`) to that module, build DOM only with `ctx.h`, call only `ctx.api` and `ctx.cli`, take texts from the module's packs with `ctx.t`; a running module then has a tab after a page reload.
4. Boundaries: no login for anyone but the asking human, no state changes through the panel on your own, no external files in a page. `ASSERTIONS.md` lists the invariants.
