"""Tests of the program's own logic against a made-up Kombinat; no Windows needed."""
import json
import sys
import tempfile
import threading
import unittest
from http.server import BaseHTTPRequestHandler, HTTPServer
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parents[1] / "windows"))
sys.dont_write_bytecode = True

from kombinat_desktop import core  # noqa: E402

TOKEN = "t" * 64


class Fake(BaseHTTPRequestHandler):
    events, runs, off, sessions, jobs = [], [], set(), [], []

    def log_message(self, *_):
        pass

    def reply(self, status, data):
        self.send_response(status)
        self.end_headers()
        self.wfile.write(json.dumps({"ok": status == 200, "data": data}).encode())

    def do_GET(self):
        if self.headers["Authorization"] != f"Bearer {TOKEN}":
            return self.reply(401, None)
        after = int(self.path.split("after=")[1].split("&")[0]) if "after=" in self.path else 0
        self.reply(200, [e for e in Fake.events if e["id"] > after] if after else Fake.events[-1:])

    def do_POST(self):
        name = self.path.split("/")[3]
        body = json.loads(self.rfile.read(int(self.headers["Content-Length"])))
        Fake.runs.append(name)
        if name in Fake.off:
            return self.reply(409, None)
        out = {
            "sessions": {"data": {"sessions": Fake.sessions, "counts": {"waiting": 1, "working": 2}}},
            "approvals": {"data": {"requests": [], "pending": 3}},
            "worker": {"jobs": Fake.jobs},
        }.get(name)
        text = json.dumps(out) if out else f"Open:\nhttp://127.0.0.1:9/#login={'a' * 64}\n"
        self.reply(200, {"status": "ok", "exit_code": 0, "stdout": text, "asked": body})


class Tests(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.server = HTTPServer(("127.0.0.1", 0), Fake)
        threading.Thread(target=cls.server.serve_forever, daemon=True).start()

    @classmethod
    def tearDownClass(cls):
        cls.server.shutdown()
        cls.server.server_close()

    def setUp(self):
        Fake.events, Fake.runs, Fake.off, Fake.sessions, Fake.jobs = [{"id": 5, "action": "x.y"}], [], set(), [], []
        self.dir = tempfile.TemporaryDirectory()
        self.addCleanup(self.dir.cleanup)
        self.settings = core.Settings(Path(self.dir.name) / "settings.json")
        self.token, self.now = TOKEN, 100.0
        self.kombinat = core.Kombinat(self.settings, lambda _: "\n".join(
            [self.token, json.dumps({"port": self.server.server_port}), json.dumps({"url": "http://127.0.0.1:9"})]))
        self.watcher = core.Watcher(self.kombinat, lambda: self.now)

    def test_modules_are_asked_only_after_news_or_time(self):
        self.assertEqual(self.watcher.poll()["approvals"], 3)
        asked = len(Fake.runs)
        Fake.events.append({"id": 6, "action": "core.module.run"})
        self.watcher.poll()
        self.assertEqual(len(Fake.runs), asked)
        Fake.events.append({"id": 7, "action": "sessions.waiting"})
        self.watcher.poll()
        self.assertEqual(len(Fake.runs), asked * 2)
        self.now += 301
        self.watcher.poll()
        self.assertEqual(len(Fake.runs), asked * 3)

    def test_missing_modules_do_not_mean_offline(self):
        Fake.off = {"sessions", "approvals"}
        state = self.watcher.poll()
        self.assertTrue(state["online"])
        self.assertEqual(core.mood(state), "calm")

    def test_offline_and_back(self):
        self.token = "wrong"
        self.assertFalse(self.watcher.poll()["online"])
        self.token = TOKEN
        self.assertTrue(self.watcher.poll()["online"])

    def test_broken_answer_from_wsl_is_offline(self):
        for text in ("", "tok\n{}\n{}", "tok\nnot json\n{}", f'{TOKEN}\n{{"port": 1}}\n{{"url": "http://evil.example"}}'):
            with self.assertRaises(core.Offline):
                core.Kombinat(self.settings, lambda _, t=text: t).connect()

    def test_work_in_wsl(self):
        def session(status, host="linux", live=True):
            return {"id": "a", "status": status, "host": host, "live": live}
        self.assertEqual(self.watcher.work_in_wsl(), {})
        Fake.sessions = [session("ready"), session("working", "windows"), session("waiting", live=False)]
        self.assertEqual(self.watcher.work_in_wsl(), {})
        Fake.sessions += [session("working"), session("waiting")]
        Fake.jobs = [{"state": "running"}, {"state": "done"}]
        self.assertEqual(self.watcher.work_in_wsl(), {"jobs": 1, "sessions": 2})
        Fake.off = {"worker"}
        self.assertEqual(self.watcher.work_in_wsl(), {"sessions": 2})

    def test_login_link(self):
        self.kombinat.connect()
        self.assertEqual(self.kombinat.login_link(), "http://127.0.0.1:9/#login=" + "a" * 64)

    def test_settings_survive_a_broken_file_and_keep_defaults(self):
        self.settings.widget(x=7, visible=True)
        again = core.Settings(self.settings.path)
        self.assertEqual((again["widget"]["x"], again["widget"]["y"], again["poll_seconds"]), (7, None, 3))
        self.settings.path.write_text("{", encoding="utf-8")
        self.assertEqual(core.Settings(self.settings.path)["distro"], "Ubuntu")

    def test_texts(self):
        self.assertEqual(set(core.TEXTS["en"]), set(core.TEXTS["pl"]))
        self.assertEqual(core.describe("pl", {"jobs": 1, "sessions": 5}), "1 zadanie, 5 sesji")
        self.assertEqual(core.describe("pl", {"sessions": 22}), "22 sesje")
        self.assertEqual(core.describe("en", {"jobs": 2}), "2 jobs")
        state = {"online": True, "counts": {"waiting": 1, "working": 2}, "approvals": 1, "sessions": []}
        self.assertEqual((core.mood(state), core.summary("en", state)), ("waiting", "2 waiting for you · 2 working"))


if __name__ == "__main__":
    unittest.main()
