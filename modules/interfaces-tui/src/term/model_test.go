package term

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
	"github.com/muesli/termenv"

	"kombinat/interfaces-tui/src/base"
)

const digest = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"

// hostile is what a module could put into any text.
const hostile = "evil\x1b[2J\x1b]0;x\x07‮\u009bnow"

// fake is a core that answers like the real one and remembers the writes.
type fake struct {
	mu     sync.Mutex
	calls  []string
	events []map[string]any
}

func (f *fake) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	ok := func(v any) { _ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "data": v}) }
	if r.Header.Get("Authorization") != "Bearer secret" {
		w.WriteHeader(401)
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": false, "error": "no"})
		return
	}
	mod := func(name, status string) map[string]any {
		return map[string]any{"name": name, "status": status, "manifest": map[string]any{"display_name": name, "version": "1.0.0", "description": hostile}}
	}
	var body struct {
		Entrypoint string   `json:"entrypoint"`
		Args       []string `json:"args"`
		Stdin      string   `json:"stdin"`
	}
	_ = json.NewDecoder(r.Body).Decode(&body)
	if r.Method == http.MethodPost {
		f.calls = append(f.calls, r.URL.Path+" "+body.Stdin+strings.Join(body.Args, ","))
	}
	switch {
	case r.URL.Path == "/api/modules":
		ok([]any{mod(base.Name, "running"), mod("approvals", "running"), mod("tasks", "running"), mod("hello", "disabled")})
	case r.URL.Path == "/api/config":
		ok(map[string]any{"core": map[string]any{"modules": map[string]any{"dir": "modules"}}, "modules": map[string]any{}})
	case r.URL.Path == "/api/events":
		var after int
		_, _ = fmt.Sscan(r.URL.Query().Get("after"), &after)
		out := []any{}
		for _, e := range f.events {
			if e["id"].(int) > after {
				out = append(out, e)
			}
		}
		ok(out)
	case strings.HasSuffix(r.URL.Path, "/run"):
		var req struct {
			Op string `json:"op"`
			ID int    `json:"id"`
		}
		_ = json.Unmarshal([]byte(body.Stdin), &req)
		var data any = map[string]any{}
		task := map[string]any{"id": 7, "title": "Ship " + hostile, "status": "planned"}
		ask := map[string]any{"id": 3, "tier": "exec", "title": "Deploy", "detail": "make deploy", "requester": "bot", "digest": digest, "state": "pending"}
		switch r.URL.Path + req.Op {
		case "/api/modules/tasks/runlist":
			data = map[string]any{"tasks": []any{task}}
		case "/api/modules/tasks/runshow":
			data = map[string]any{"task": task, "comments": []any{map[string]any{"id": 1, "author": "ala", "text": "hi", "replies": []any{}}}}
		case "/api/modules/approvals/runlist":
			data = map[string]any{"requests": []any{ask}}
		case "/api/modules/approvals/runshow":
			data = map[string]any{"request": ask, "stamps": []any{}}
		}
		out, _ := json.Marshal(map[string]any{"ok": true, "data": data})
		ok(map[string]any{"status": "ok", "stdout": string(out)})
	default:
		ok(map[string]any{})
	}
}

func (f *fake) wrote(t *testing.T, want string) {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, c := range f.calls {
		if strings.Contains(c, want) {
			return
		}
	}
	t.Fatalf("no call with %q in %q", want, f.calls)
}

func start(t *testing.T) (*Model, *fake) {
	t.Helper()
	lipgloss.SetColorProfile(termenv.TrueColor)
	f := &fake{events: []map[string]any{
		{"id": 1, "ts": "2026-12-01T10:00:00Z", "actor": "cli", "action": "core.module.run", "summary": "bad run", "payload": map[string]any{"exit_code": 2}},
		{"id": 2, "ts": "2026-12-01T10:00:01Z", "actor": "web", "action": "tasks.add", "summary": hostile},
	}}
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	u, _ := url.Parse(srv.URL)
	root := t.TempDir()
	for name, text := range map[string]string{"var/run/api.json": `{"port":` + u.Port() + `}`, "secrets/token-tui": "secret\n", "modules/tasks/MODULE.md": "# Tasks docs\n\n" + hostile} {
		p := filepath.Join(root, name)
		if os.MkdirAll(filepath.Dir(p), 0o700) != nil || os.WriteFile(p, []byte(text), 0o600) != nil {
			t.Fatal(p)
		}
	}
	m := New(base.NewClient(root), base.Defaults(), "en", "home")
	m.still = true
	m.Update(tea.WindowSizeMsg{Width: 90, Height: 24})
	m.drain(m.Init())
	return m, f
}

func press(m *Model, keys ...string) {
	special := map[string]tea.KeyType{"enter": tea.KeyEnter, "esc": tea.KeyEsc, "tab": tea.KeyTab, "down": tea.KeyDown, "up": tea.KeyUp, "ctrl+k": tea.KeyCtrlK, "ctrl+r": tea.KeyCtrlR}
	for _, k := range keys {
		msg := tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(k)}
		if kt, ok := special[k]; ok {
			msg = tea.KeyMsg{Type: kt}
		}
		_, cmd := m.Update(msg)
		m.drain(cmd)
	}
}

// frame checks what every frame must hold: its size, and no control byte but our own colors.
func frame(t *testing.T, m *Model) string {
	t.Helper()
	v := m.View()
	lines := strings.Split(v, "\n")
	if len(lines) != m.h {
		t.Fatalf("%s: %d lines, want %d\n%s", m.place, len(lines), m.h, v)
	}
	for _, l := range lines {
		if w := ansi.StringWidth(l); w > m.w {
			t.Fatalf("%s: line of %d columns, want at most %d: %q", m.place, w, m.w, l)
		}
	}
	for _, bad := range []string{"\x1b[2J", "\x1b]", "\x07", "‮", "\u009b", "\r"} {
		if strings.Contains(v, bad) {
			t.Fatalf("%s: frame holds %q", m.place, bad)
		}
	}
	return ansi.Strip(v)
}

func has(t *testing.T, s string, wants ...string) {
	t.Helper()
	for _, w := range wants {
		if !strings.Contains(s, w) {
			t.Fatalf("no %q in:\n%s", w, s)
		}
	}
}

func TestPlaces(t *testing.T) {
	m, _ := start(t)
	has(t, frame(t, m), "Waiting for your stamp: 1", "Modules running: 3/4", "Planned: 1", "bad run")
	wants := map[string]string{"inbox": "Deploy", "work": "Ship evil", "modules": "hello", "log": "tasks.add", "config": "modules"}
	for i, p := range base.Places {
		press(m, fmt.Sprint(i+1))
		if m.place != p {
			t.Fatalf("key %d opened %s", i+1, m.place)
		}
		has(t, frame(t, m), wants[p])
		for _, size := range [][2]int{{20, 8}, {200, 60}, {5, 5}} {
			m.Update(tea.WindowSizeMsg{Width: size[0], Height: size[1]})
			frame(t, m)
			press(m, ":")
			frame(t, m)
			press(m, "esc", "?")
			frame(t, m)
			press(m, "esc")
		}
		m.Update(tea.WindowSizeMsg{Width: 90, Height: 24})
	}
}

func TestStampSendsTheDigestOnScreen(t *testing.T) {
	m, f := start(t)
	press(m, "2", "a") // a list row cannot be stamped unseen
	if m.mode != modeList {
		t.Fatal("stamped from the list")
	}
	press(m, "enter")
	has(t, frame(t, m), "make deploy", "approve")
	press(m, "a", "o", "k", "enter")
	f.wrote(t, `"op":"approve"`)
	f.wrote(t, digest)
	f.wrote(t, `"reason":"ok"`)
	press(m, "r", "esc")
	for _, c := range f.calls {
		if strings.Contains(c, `"op":"reject"`) {
			t.Fatal("a cancelled prompt rejected")
		}
	}
}

func TestWorkAndModules(t *testing.T) {
	m, f := start(t)
	press(m, "3", ">")
	f.wrote(t, `"status":"queued"`)
	press(m, "a", "N", "e", "w", "enter")
	f.wrote(t, `"title":"New"`)
	press(m, "enter", "c", "h", "o", "enter")
	f.wrote(t, `"op":"comment.add"`)
	press(m, "esc", "4", "G", "e")
	f.wrote(t, "/api/modules/hello/enable")
	press(m, "g", "down", "down", "d")
	has(t, frame(t, m), "Tasks docs")
}

func TestPalette(t *testing.T) {
	m, f := start(t)
	press(m, "ctrl+k")
	for _, r := range "go lo" {
		press(m, string(r))
	}
	press(m, "enter")
	if m.place != "log" {
		t.Fatalf("palette opened %s", m.place)
	}
	for _, r := range ":run tasks list 'a b'" {
		press(m, string(r))
	}
	press(m, "enter")
	f.wrote(t, "/api/modules/tasks/run list,a b")
	press(m, "esc", ":", "z", "z", "enter")
	has(t, frame(t, m), "Not a full command")
	for _, r := range ":lang pl" {
		press(m, string(r))
	}
	press(m, "enter")
	has(t, frame(t, m), "Dziennik")
}

func TestEvents(t *testing.T) {
	m, f := start(t)
	press(m, "5", "f")
	s := frame(t, m)
	has(t, s, "bad run")
	if strings.Contains(s, "tasks.add") {
		t.Fatal("failures only shows everything")
	}
	press(m, "f", "/", "w", "e", "b", "enter")
	if s = frame(t, m); strings.Contains(s, "bad run") {
		t.Fatal("the filter shows everything")
	}
	before := len(f.calls)
	// A module run is no change: it must not load anything, or every load would cause the next.
	f.events = append(f.events, map[string]any{"id": 3, "ts": "2026-12-01T10:00:02Z", "action": "core.module.run", "subject": "tasks"})
	m.drain(m.loadEvents(true))
	if len(f.calls) != before || m.lastID != 3 {
		t.Fatalf("a run reloaded something: %q", f.calls[before:])
	}
	f.events = append(f.events, map[string]any{"id": 4, "ts": "2026-12-01T10:00:03Z", "action": "tasks.update"})
	m.drain(m.loadEvents(true))
	if len(f.calls) != before+1 {
		t.Fatalf("a task change reloads the tasks once, got %q", f.calls[before:])
	}
	// The same answer twice adds nothing.
	n := len(m.events)
	m.Update(eventsMsg{list: []base.Event{{ID: 4}}, after: 3})
	if len(m.events) != n {
		t.Fatal("an old answer was added again")
	}
}

func TestOffline(t *testing.T) {
	m, _ := start(t)
	if err := os.Remove(filepath.Join(m.c.Root, "var/run/api.json")); err != nil {
		t.Fatal(err)
	}
	m.drain(m.loadEvents(true))
	has(t, frame(t, m), "the core is not running", "Deploy"[:0])
	if len(m.tasks) != 1 {
		t.Fatal("the last data is gone")
	}
}

func TestMouse(t *testing.T) {
	m, _ := start(t)
	for _, tb := range m.tabs() {
		m.Update(tea.MouseMsg{X: tb.from + 1, Y: 0, Button: tea.MouseButtonLeft, Action: tea.MouseActionPress})
		if m.place != tb.place {
			t.Fatalf("click opened %s, want %s", m.place, tb.place)
		}
	}
	m.goTo("modules")
	m.Update(tea.MouseMsg{X: 3, Y: 4, Button: tea.MouseButtonLeft, Action: tea.MouseActionPress})
	if m.at() != 2 {
		t.Fatalf("click selected row %d", m.at())
	}
}
