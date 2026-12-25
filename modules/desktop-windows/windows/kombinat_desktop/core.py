"""What the program knows, without a window: settings, the local API of Kombinat, the state it shows.

Every number comes from the core API on this computer. The token is read from WSL when it is needed, stays in memory
and never reaches a page or the log. Nothing here imports a Windows library, so the tests run anywhere.
"""
from __future__ import annotations

import json
import subprocess
import threading
import time
import urllib.error
import urllib.request
from pathlib import Path

NO_WINDOW = 0x08000000
DEFAULTS = {
    # Written by the installer.
    "distro": "Ubuntu",
    "root": "~/.kombinat",
    # The program starts WSL; Quit waits for work in it and then lets it stop.
    "wsl_with_app": True,
    "poll_seconds": 3,
    # Without news the whole state is read again after this time.
    "refresh_seconds": 300,
    "widget": {"visible": False, "x": None, "y": None},
}
# Kombinat lies in WSL, so one command there answers the token and both addresses.
READ_WSL = (
    'case $1 in "~/"*) cd "$HOME/${1#??}";; *) cd "$1";; esac || exit 1; '
    'for f in secrets/token-desktop secrets/api_token; do [ -s "$f" ] && { head -n 1 "$f"; break; }; done; '
    "tr -d '\\n' <var/run/api.json; echo; tr -d '\\n' <var/modules/interfaces-web/ui.json"
)
NEWS = ("sessions.", "approvals.", "worker.", "core.module.enable", "core.module.disable")


class Offline(Exception):
    """Kombinat does not answer (yet)."""


class Settings:
    def __init__(self, path: Path):
        self.path = path
        self.data = json.loads(json.dumps(DEFAULTS))
        try:
            saved = json.loads(path.read_text(encoding="utf-8-sig"))
        except (OSError, ValueError):
            saved = {}
        for key, value in saved.items() if isinstance(saved, dict) else ():
            if isinstance(self.data.get(key), dict):
                if isinstance(value, dict):
                    self.data[key].update(value)
            else:
                self.data[key] = value

    def __getitem__(self, key: str):
        return self.data[key]

    def widget(self, **changes) -> None:
        self.data["widget"].update(changes)
        self.save()

    def save(self) -> None:
        part = self.path.with_suffix(".part")
        part.write_text(json.dumps(self.data, indent=2), encoding="utf-8")
        part.replace(self.path)


def wsl_reader(settings: Settings) -> str:
    done = subprocess.run(
        ["wsl.exe", "-d", settings["distro"], "--exec", "bash", "-c", READ_WSL, "kombinat", settings["root"]],
        capture_output=True, timeout=40, creationflags=NO_WINDOW, check=False)
    if done.returncode != 0:
        raise Offline("WSL has no running Kombinat")
    return done.stdout.decode("utf-8", "replace")


class Kombinat:
    def __init__(self, settings: Settings, reader=wsl_reader):
        self.settings = settings
        self.reader = reader
        self.token = self.api = self.panel = ""
        self.lock = threading.Lock()
        # Local traffic never goes through a proxy from the system settings.
        self.opener = urllib.request.build_opener(urllib.request.ProxyHandler({}))

    def connect(self) -> None:
        try:
            lines = self.reader(self.settings).splitlines()
            api, ui = json.loads(lines[1]), json.loads(lines[2])
            token, url, panel = lines[0].strip(), f"http://127.0.0.1:{int(api['port'])}", ui["url"]
        except (OSError, subprocess.SubprocessError, ValueError, LookupError, TypeError) as err:
            raise Offline(type(err).__name__) from err
        if not token or not panel.startswith("http://127.0.0.1:"):
            raise Offline("no token or no local panel")
        self.token, self.api, self.panel = token, url, panel

    def call(self, path: str, body: dict | None = None):
        with self.lock:
            if not self.token:
                self.connect()
        request = urllib.request.Request(
            self.api + path, data=None if body is None else json.dumps(body).encode(),
            headers={"Authorization": f"Bearer {self.token}", "Content-Type": "application/json"})
        try:
            with self.opener.open(request, timeout=35) as answer:
                return json.load(answer)["data"]
        except urllib.error.HTTPError as err:
            if err.code == 401:
                self.token = ""
                raise Offline("the token changed") from err
            raise LookupError(f"{path}: HTTP {err.code}") from err
        except (OSError, ValueError, LookupError) as err:
            # The next try asks WSL again: Kombinat may come back on another port.
            self.token = ""
            raise Offline(type(err).__name__) from err

    def run(self, module: str, entrypoint: str, **more) -> str:
        """The output of one run; LookupError when the module is off or the run failed."""
        result = self.call(f"/api/modules/{module}/run", {"entrypoint": entrypoint, **more})
        if not isinstance(result, dict) or result.get("status") != "ok":
            raise LookupError(f"{module}: run failed")
        return result.get("stdout") or ""

    def ask(self, module: str, request: dict) -> dict:
        try:
            data = json.loads(self.run(module, "api", stdin=json.dumps(request)))["data"]
        except (ValueError, KeyError, TypeError) as err:
            raise LookupError(f"{module}: unexpected answer") from err
        return data if isinstance(data, dict) else {}

    def login_link(self) -> str:
        """A one-time link for this program's own window."""
        for word in self.run("interfaces-web", "cli", args=["link"]).split():
            if word.startswith(self.panel + "/#login="):
                return word
        raise LookupError("no login link")


EMPTY = {"online": False, "counts": {}, "approvals": 0, "sessions": []}


class Watcher:
    """The state for the icon and the widget. Reading the event log is free; a module run is an event of its own,
    so the modules are asked only after news, or when the last answer got old."""

    def __init__(self, kombinat: Kombinat, clock=time.monotonic):
        self.kombinat = kombinat
        self.clock = clock
        self.state = dict(EMPTY)
        self.last_id = 0
        self.read_at = None

    def poll(self) -> dict:
        try:
            fresh = self.news()
            if fresh or self.read_at is None or self.clock() - self.read_at >= self.kombinat.settings["refresh_seconds"]:
                self.refresh()
        except (Offline, LookupError):
            self.state = {**self.state, "online": False}
            self.read_at = None
        return self.state

    def news(self) -> bool:
        first = self.last_id == 0
        events = self.kombinat.call("/api/events?limit=1" if first else f"/api/events?after={self.last_id}&limit=200") or []
        ids = [e["id"] for e in events]
        self.last_id = max(ids, default=self.last_id)
        return first or any(str(e.get("action", "")).startswith(NEWS) for e in events)

    def optional(self, module: str, request: dict) -> dict:
        try:
            return self.kombinat.ask(module, request)
        except LookupError:
            return {}  # the module is off: the program works without it

    def refresh(self) -> None:
        sessions = self.optional("sessions", {"op": "list"})
        approvals = self.optional("approvals", {"op": "list", "limit": 1})
        keep = ("id", "title", "project", "kind", "status", "since", "live", "host")
        pending = approvals.get("pending")
        self.state = {
            "online": True,
            "counts": sessions.get("counts") or {},
            "approvals": pending if isinstance(pending, int) else 0,
            "sessions": [{k: s.get(k) for k in keep} for s in sessions.get("sessions") or []],
        }
        self.read_at = self.clock()

    def work_in_wsl(self) -> dict:
        """What would stop with WSL: running jobs, and live sessions in it that work or wait for the human. A session
        that is idle may go: its conversation stays and can be resumed. Without an answer nothing is known to work."""
        try:
            self.refresh()
            jobs = json.loads(self.kombinat.run("worker", "cli", args=["--json", "list"]))
        except Offline:
            return {}
        except (LookupError, ValueError):
            jobs = None
        found = {
            "jobs": count_running(jobs),
            "sessions": sum(1 for s in self.state["sessions"]
                            if s["live"] and s["host"] == "linux" and s["status"] in ("working", "waiting")),
        }
        return {k: n for k, n in found.items() if n}


def count_running(value) -> int:
    if isinstance(value, dict):
        return int(value.get("state") == "running") + sum(count_running(v) for v in value.values())
    return sum(count_running(v) for v in value) if isinstance(value, list) else 0


def mood(state: dict) -> str:
    counts = state["counts"]
    if not state["online"]:
        return "offline"
    if counts.get("waiting") or state["approvals"]:
        return "waiting"
    return "working" if counts.get("working") else "calm"


def plural(lang: str, n: int, forms: dict) -> str:
    if lang == "pl":
        few = n % 10 in (2, 3, 4) and n % 100 not in (12, 13, 14)
        return forms["pl"][0 if n == 1 else 1 if few else 2]
    return forms["en"][0 if n == 1 else 1]


NOUNS = {
    "jobs": {"en": ("job", "jobs"), "pl": ("zadanie", "zadania", "zadań")},
    "sessions": {"en": ("session", "sessions"), "pl": ("sesja", "sesje", "sesji")},
}
TEXTS = {
    "en": {
        "open": "Open Kombinat", "widget": "Widget on the desktop", "autostart": "Start with Windows", "quit": "Quit",
        "quit_now": "Quit now", "stay": "Don't quit", "offline": "not responding", "calm": "all quiet",
        "waiting": "{n} waiting for you", "working": "{n} working", "closing": "closes when the work ends: {work}",
        "still": "Kombinat is still working",
        "still_long": "Working in WSL: {work}. Kombinat closes by itself when that ends. “Quit now” in the icon's menu stops the work.",
        "loading": "Starting Kombinat…",
        "no_answer": "Kombinat still does not answer. It keeps trying; the log is in {log}.",
    },
    "pl": {
        "open": "Otwórz Kombinat", "widget": "Widget na pulpicie", "autostart": "Uruchamiaj z Windows", "quit": "Zamknij",
        "quit_now": "Zamknij teraz", "stay": "Nie zamykaj", "offline": "nie odpowiada", "calm": "spokój",
        "waiting": "{n} czeka na Ciebie", "working": "{n} pracuje", "closing": "zamknie się po zakończeniu pracy: {work}",
        "still": "Kombinat jeszcze pracuje",
        "still_long": "W WSL pracuje: {work}. Kombinat sam się zamknie, gdy praca się skończy. „Zamknij teraz” w menu ikony przerywa pracę.",
        "loading": "Uruchamiam Kombinat…",
        "no_answer": "Kombinat nadal nie odpowiada. Program próbuje dalej; dziennik jest w {log}.",
    },
}


def describe(lang: str, work: dict) -> str:
    return ", ".join(f"{n} {plural(lang, n, NOUNS[k])}" for k, n in work.items())


def summary(lang: str, state: dict) -> str:
    """The text of the icon."""
    t = TEXTS[lang]
    if not state["online"]:
        return t["offline"]
    waiting = (state["counts"].get("waiting") or 0) + state["approvals"]
    working = state["counts"].get("working") or 0
    parts = [t["waiting"].format(n=waiting)] if waiting else []
    if working:
        parts.append(t["working"].format(n=working))
    return " · ".join(parts) or t["calm"]
