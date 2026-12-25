"""The windows: the panel, the tray icon and the widget."""
from __future__ import annotations

import html
import logging
import logging.handlers
import os
import sys
import threading
import time
from pathlib import Path

import pystray
import webview

from . import core, win
from .icon import draw

HOME = Path(__file__).resolve().parents[1]
NAME = "KombinatDesktop"
STARTUP = Path(os.environ["APPDATA"]) / "Microsoft/Windows/Start Menu/Programs/Startup/Kombinat.lnk"
LOG = HOME / "desktop.log"
log = logging.getLogger("kombinat")


def start_log() -> None:
    handler = logging.handlers.RotatingFileHandler(LOG, maxBytes=300_000, backupCount=1, encoding="utf-8")
    logging.basicConfig(level=logging.INFO, handlers=[handler], format="%(asctime)s %(levelname)s %(message)s")
    sys.excepthook = lambda *e: log.critical("unhandled", exc_info=e)
    threading.excepthook = lambda a: log.critical("unhandled in a thread", exc_info=(a.exc_type, a.exc_value, a.exc_traceback))


def waiting_page(text: str) -> str:
    return ("<!doctype html><meta charset=utf-8><style>body{margin:0;height:100vh;display:grid;place-items:center;"
            "background:#0c0c0d;color:#a5a5aa;font:16px 'Segoe UI',sans-serif}</style><p>" + html.escape(text))


class App:
    def __init__(self, hidden: bool):
        self.settings = core.Settings(HOME / "settings.json")
        self.lang = win.language()
        self.t = core.TEXTS[self.lang]
        self.kombinat = core.Kombinat(self.settings)
        self.watcher = core.Watcher(self.kombinat)
        self.asking = threading.Lock()  # one question to Kombinat at a time
        self.hidden = hidden
        self.stopping = threading.Event()
        self.closing_after: dict | None = None  # the work Quit waits for
        self.loaded = False
        self.mood = ""
        self.hold = None
        self.tray = None
        self.window = webview.create_window(
            "Kombinat", html=waiting_page(self.t["loading"]), width=1440, height=900, min_size=(860, 560),
            background_color="#0c0c0d", hidden=hidden, text_select=True)
        self.window.events.closing += self.on_closing
        self.widget = Widget(self)

    @property
    def state(self) -> dict:
        return self.watcher.state

    def run(self) -> None:
        if self.settings["wsl_with_app"]:
            self.hold = win.hold_wsl(self.settings["distro"])
            log.info("holding WSL: %s", bool(self.hold))
        webview.start(self.background, private_mode=False, storage_path=str(HOME / "webview"), icon=str(HOME / "kombinat.ico"))
        self.stopping.set()
        if self.tray:
            self.tray.stop()
        if self.hold:
            self.hold.kill()
        log.info("end")

    def background(self) -> None:
        self.build_tray()
        for target in (self.poll_loop, self.signal_loop, self.widget.loop):
            threading.Thread(target=target, daemon=True).start()

    # --- State.

    def poll_loop(self) -> None:
        started, warned, asked = time.monotonic(), False, time.monotonic()
        while not self.stopping.is_set():
            was = self.state["online"]
            with self.asking:
                state = self.watcher.poll()
            if state["online"] != was:
                log.info("Kombinat answers: %s", state["online"])
            if state["online"] and not self.loaded:
                self.load_panel()
            elif not self.loaded and not warned and time.monotonic() - started > 60:
                warned = True
                self.window.load_html(waiting_page(self.t["no_answer"].format(log=LOG)))
            # While Quit waits, look again now and then: each look asks three modules.
            if self.closing_after is not None and time.monotonic() - asked > 20:
                asked = time.monotonic()
                self.quit()
            self.show_state()
            self.stopping.wait(self.settings["poll_seconds"])

    def load_panel(self) -> None:
        """Opens the panel. The window keeps its login between starts; when it has none, a one-time link gives it one."""
        self.loaded = True
        try:
            self.window.load_url(self.kombinat.panel + "/")
            for _ in range(20):
                time.sleep(0.5)
                seen = self.window.evaluate_js(
                    "document.querySelector('.login') ? 'login' : document.querySelector('.top:not([hidden])') ? 'in' : ''")
                if seen:
                    break
            if seen != "in":
                self.window.load_url(self.kombinat.login_link())
            log.info("panel opened (%s)", seen or "no page")
        except (core.Offline, LookupError) as err:
            self.loaded = False
            log.warning("no login: %s", type(err).__name__)

    def show_state(self) -> None:
        if not self.tray:
            return
        mood = core.mood(self.state)
        if mood != self.mood:
            self.mood = mood
            self.tray.icon = draw(mood)
        text = core.summary(self.lang, self.state)
        if self.closing_after is not None:
            text = self.t["closing"].format(work=core.describe(self.lang, self.closing_after))
        self.tray.title = ("Kombinat · " + text)[:127]  # the limit of Windows

    # --- The human.

    def signal_loop(self) -> None:
        signals = [(win.Signal(NAME + ".show"), self.open), (win.Signal(NAME + ".quit"), self.quit)]
        while not self.stopping.is_set():
            for signal, action in signals:
                if signal.wait(250):
                    action()

    def open(self, *_) -> None:
        self.stay()
        self.window.show()
        win.bring_forward(self.window.native.Handle.ToInt64())

    def on_closing(self) -> bool:
        """The X hides the window: the icon, the widget and WSL stay."""
        if self.stopping.is_set():
            return True
        self.window.hide()
        return False

    def quit(self, *_, now: bool = False) -> None:
        if self.settings["wsl_with_app"] and not now:
            with self.asking:
                work = self.watcher.work_in_wsl()
            if work:
                if self.closing_after is None:
                    log.info("quit waits: %s", work)
                    self.window.hide()
                    self.tray.notify(self.t["still_long"].format(work=core.describe(self.lang, work)), self.t["still"])
                self.closing_after = work
                self.show_state()
                self.tray.update_menu()
                return
        log.info("quit")
        self.stopping.set()
        for window in list(webview.windows):
            window.destroy()

    def stay(self, *_) -> None:
        if self.closing_after is not None:
            self.closing_after = None
            self.show_state()
            self.tray.update_menu()

    def toggle_autostart(self, *_) -> None:
        if STARTUP.exists():
            STARTUP.unlink()
        else:
            win.make_shortcut(str(STARTUP), str(Path(sys.executable).with_name("pythonw.exe")), f'"{HOME / "Kombinat.pyw"}" --hidden', str(HOME))

    def build_tray(self) -> None:
        t, item = self.t, pystray.MenuItem

        def waits(_) -> bool:
            return self.closing_after is not None

        self.tray = pystray.Icon("Kombinat", draw("offline"), "Kombinat", pystray.Menu(
            item(t["open"], self.open, default=True),
            item(t["widget"], lambda *_: self.widget.show(not self.settings["widget"]["visible"]),
                 checked=lambda _: self.settings["widget"]["visible"]),
            item(t["autostart"], self.toggle_autostart, checked=lambda _: STARTUP.exists()),
            pystray.Menu.SEPARATOR,
            item(t["stay"], self.stay, visible=waits),
            item(lambda i: t["quit_now" if waits(i) else "quit"], lambda *_: self.quit(now=self.closing_after is not None))))
        threading.Thread(target=self.tray.run, daemon=True).start()


class Widget:
    """A thin bar over every window. The mouse passes through it to the program below; resting on it unfolds the list, and
    while Ctrl is held over it the bar takes the mouse: it can be dragged, a session opens the panel, the cross hides it."""

    WIDTH, HEIGHT = 340, 44

    def __init__(self, app: App):
        self.app = app
        self.hwnd = 0
        self.open = self.grab = self.up = False
        self.sizes = {False: (self.WIDTH, self.HEIGHT), True: (self.WIDTH, self.HEIGHT)}
        self.window = webview.create_window(
            "Kombinat widget", html=(Path(__file__).parent / "widget.html").read_text(encoding="utf-8"), js_api=WidgetApi(self),
            width=self.WIDTH, height=self.HEIGHT, x=-4000, y=-4000, min_size=(100, 30), frameless=True, easy_drag=False,
            on_top=True, focus=False, resizable=False, shadow=False, background_color="#0c0c0d")

    @property
    def visible(self) -> bool:
        return self.app.settings["widget"]["visible"] and self.app.closing_after is None

    def loop(self) -> None:
        self.window.events.shown.wait()
        time.sleep(0.5)
        self.hwnd = self.window.native.Handle.ToInt64()
        win.make_overlay(self.hwnd)
        shown, left_at = False, 0.0
        while not self.app.stopping.is_set():
            if self.visible != shown:
                shown = self.visible
                self.mode(False, False)
                win.show(self.hwnd, shown)
                self.arrange()
            if not shown:
                self.app.stopping.wait(0.3)
                continue
            now = time.monotonic()
            x, y = win.cursor()
            left, top, right, bottom = win.rect_of(self.hwnd)
            inside = left <= x < right and top <= y < bottom
            left_at = now if inside else left_at
            if inside and win.pressed(win.CTRL) and not self.grab:
                self.mode(self.open, True)
            elif self.grab and not win.pressed(win.CTRL) and not win.pressed(win.LEFT_BUTTON):
                self.remember()
                self.mode(self.open, False)
            elif not self.grab and (inside or now - left_at < 0.35) != self.open:
                self.mode(not self.open, False)
            self.app.stopping.wait(0.08)

    def mode(self, is_open: bool, grab: bool) -> None:
        if (is_open, grab) == (self.open, self.grab):
            return
        if is_open and not self.open:
            x, y, _, area = self.anchor()
            self.up = y + self.pixels(self.sizes[True])[1] > area[3]
        self.open, self.grab = is_open, grab
        win.click_through(self.hwnd, not grab)
        flags = [str(v).lower() for v in (is_open, grab, self.up)]
        self.window.evaluate_js(f"widget.mode({', '.join(flags)})")
        self.arrange()

    def pixels(self, size: tuple[int, int]) -> tuple[int, int]:
        scale = win.scale_of(self.hwnd)
        return round(size[0] * scale), round(size[1] * scale)

    def anchor(self) -> tuple[int, int, tuple[int, int], win.Rect]:
        """The corner of the folded bar, its size and the monitor's area; the top right corner of the main monitor when
        no place was chosen, or the chosen one is on no monitor any more."""
        width, height = self.pixels(self.sizes[False])
        x, y = (self.app.settings["widget"][k] for k in ("x", "y"))
        area = win.work_area((x, y, x + width, y + height), nearest=False) if isinstance(x, int) and isinstance(y, int) else None
        if not area:
            area = win.work_area((0, 0, 1, 1))
            x, y = area[2] - width - 24, area[1] + 24
        return x, y, (width, height), area

    def arrange(self) -> None:
        if not self.hwnd or self.grab:
            return
        x, y, (_, bar), area = self.anchor()
        width, height = self.pixels(self.sizes[self.open])
        x = max(area[0], min(x, area[2] - width))
        win.place(self.hwnd, x, y + bar - height if self.open and self.up else y, width, height)

    def remember(self) -> None:
        left, top, _, bottom = win.rect_of(self.hwnd)
        if self.open and self.up:
            top = bottom - self.pixels(self.sizes[False])[1]
        saved = self.app.settings["widget"]
        if (left, top) != (saved["x"], saved["y"]):
            self.app.settings.widget(x=left, y=top)

    def show(self, on: bool) -> None:
        self.app.settings.widget(visible=on)
        self.app.tray.update_menu()


class WidgetApi:
    """What the widget's page may call."""

    def __init__(self, widget: Widget):
        self._widget = widget

    def state(self) -> dict:
        return {**self._widget.app.state, "lang": self._widget.app.lang}

    def size(self, is_open: bool, width: int, height: int) -> None:
        self._widget.sizes[bool(is_open)] = (max(120, int(width)), max(30, int(height)))
        self._widget.arrange()

    def open(self) -> None:
        self._widget.app.open()

    def hide(self) -> None:
        self._widget.show(False)


def main(arguments: list[str]) -> None:
    win.as_program("Szmelc.Kombinat")
    if not win.first_copy(NAME):
        win.Signal(NAME + (".quit" if "--quit" in arguments else ".show")).send()
        return
    if "--quit" in arguments:
        return
    start_log()
    log.info("start")
    App("--hidden" in arguments).run()
