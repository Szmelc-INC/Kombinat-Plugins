package wf

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeWorker answers like the worker's cli over a fake bus.
type fakeWorker struct {
	jobs    []map[string]any
	prompts []string
	args    [][]string
	answer  func(n int, title, prompt string) (state, text string)
	lose    bool // carry the next enqueue out, but lose the answer
	down    bool
	refuse  func(args []string) string                                          // why the next enqueue is refused, "" = it is not
	refusal int                                                                 // the exit code of that, 0 = 4
	stamps  func(args []string, stdin string) (exit int, stdout, stderr string) // approvals of whole runs, nil = it knows none
	cancels int
	notices []string

	mu      sync.Mutex
	asked   []string                                    // what the assertions module was asked
	verdict func(request string) (exit int, doc string) // its answer
}

func (f *fakeWorker) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	out := func(code int, v any) {
		w.WriteHeader(code)
		_ = json.NewEncoder(w).Encode(v)
	}
	if r.URL.Path == "/events" {
		out(201, map[string]any{"ok": true, "data": map[string]any{}})
		return
	}
	if strings.Contains(r.URL.Path, "/assertions/") {
		var q struct {
			Entrypoint string `json:"entrypoint"`
			Stdin      string `json:"stdin"`
		}
		_ = json.NewDecoder(r.Body).Decode(&q)
		f.mu.Lock()
		f.asked = append(f.asked, q.Entrypoint+" "+q.Stdin)
		f.mu.Unlock()
		if f.verdict == nil {
			out(404, map[string]any{"ok": false, "error": "assertions is not running"})
			return
		}
		exit, doc := f.verdict(q.Stdin)
		out(200, map[string]any{"ok": true, "data": map[string]any{"status": map[bool]string{true: "ok", false: "failed"}[exit == 0], "exit_code": exit, "stdout": doc}})
		return
	}
	if f.down {
		out(404, map[string]any{"ok": false, "error": "worker is not running"})
		return
	}
	var q struct {
		Args  []string `json:"args"`
		Stdin string   `json:"stdin"`
	}
	raw, _ := io.ReadAll(r.Body)
	_ = json.Unmarshal(raw, &q)
	res := map[string]any{"status": "ok", "exit_code": 0}
	give := func(v any) { b, _ := json.Marshal(v); res["stdout"] = string(b) }
	if strings.Contains(r.URL.Path, "/notifications/") {
		f.notices = append(f.notices, strings.Join(q.Args, "|"))
		out(200, map[string]any{"ok": true, "data": res})
		return
	}
	job := func() map[string]any {
		var id int
		fmt.Sscan(q.Args[2], &id)
		return f.jobs[id-1]
	}
	switch q.Args[1] {
	case "enqueue":
		if f.refuse != nil {
			if why := f.refuse(q.Args); why != "" {
				res["status"], res["exit_code"], res["stderr"] = "failed", max(4, f.refusal), "worker: "+why
				break
			}
		}
		title := q.Args[slices.Index(q.Args, "--title")+1]
		f.prompts, f.args = append(f.prompts, q.Stdin), append(f.args, q.Args)
		state, text := f.answer(len(f.jobs)+1, title, q.Stdin)
		f.jobs = append(f.jobs, map[string]any{"id": len(f.jobs) + 1, "title": title, "state": state, "agent": q.Args[2], "text": text, "error": text, "approval": 7})
		if q.Args[2] == "auto" { // a dispatch, with a job of the same number behind it
			f.jobs[len(f.jobs)-1]["job"] = len(f.jobs)
		}
		give(f.jobs[len(f.jobs)-1])
		if f.lose {
			f.lose = false
			res["status"], res["exit_code"], res["stdout"] = "timeout", -1, ""
		}
	case "runstamp":
		exit, stdout, stderr := 2, "", "worker: unknown command runstamp"
		if f.stamps != nil {
			exit, stdout, stderr = f.stamps(q.Args[2:], q.Stdin)
		}
		res["exit_code"], res["stdout"], res["stderr"] = exit, stdout, stderr
		if exit != 0 {
			res["status"] = "failed"
		}
	case "show":
		give(job())
	case "output":
		give(map[string]any{"output": job()["text"]})
	case "list":
		give(f.jobs)
	case "cancel":
		f.cancels++
		job()["state"] = "cancelled"
		give(job())
	}
	out(200, map[string]any{"ok": true, "data": res})
}

type rig struct {
	t *testing.T
	f *fakeWorker
	e *engine
	s Store
	c Config
}

func newRig(t *testing.T, answer func(n int, title, prompt string) (string, string)) *rig {
	t.Helper()
	t.Setenv("KOMBINAT_DATA", t.TempDir())
	t.Setenv("KOMBINAT_CONFIG", `{"agents":{"text":"thinker","full":"maker"}}`)
	t.Setenv("KOMBINAT_ACTOR", "")
	t.Setenv("KOMBINAT_BUS", "")
	t.Setenv("KOMBINAT_EVENTS", "")
	f := &fakeWorker{answer: answer}
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	c, err := loadConfig()
	if err != nil {
		t.Fatal(err)
	}
	s, err := openStore()
	if err != nil {
		t.Fatal(err)
	}
	g := &rig{t: t, f: f, s: s, c: c}
	g.restart()
	g.e.bus.client = &http.Client{Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "tcp", srv.Listener.Addr().String())
	}}}
	return g
}

// restart forgets everything the engine kept in memory, like a crash.
func (g *rig) restart() {
	b := &bus{}
	if g.e != nil {
		b = g.e.bus
	}
	g.e = newEngine(g.c, g.s, b, g.t.Logf)
}

func (g *rig) turns(n int) {
	g.t.Helper()
	for range n {
		if _, err := g.e.turn(context.Background(), nil); err != nil {
			g.t.Fatal(err)
		}
	}
}

func (g *rig) ask(q string) runView {
	g.t.Helper()
	v, err := g.try(q)
	if err != nil {
		g.t.Fatalf("%s: %v", q, err)
	}
	return v
}

func (g *rig) try(q string) (runView, error) {
	var r request
	if err := json.Unmarshal([]byte(q), &r); err != nil {
		g.t.Fatal(err)
	}
	v, err := handle(r)
	out, _ := v.(runView)
	return out, err
}

func (v runView) is(path string) string {
	for _, s := range v.Steps {
		if s.Path == path {
			return s.Status
		}
	}
	return "missing"
}

func (g *rig) want(id int64, status string, steps ...string) runView {
	g.t.Helper()
	v := g.ask(fmt.Sprintf(`{"op":"get","id":%d}`, id))
	if v.Status != status {
		g.t.Fatalf("run %d is %s (%s), want %s", id, v.Status, v.Error, status)
	}
	for _, s := range steps {
		p, st, _ := strings.Cut(s, "=")
		if got := v.is(p); got != st {
			g.t.Fatalf("step %s is %s, want %s", p, got, st)
		}
	}
	return v
}

func quote(v any) string { b, _ := json.Marshal(v); return string(b) }

func TestLibraryIsValid(t *testing.T) {
	newRig(t, nil)
	s, _ := openStore()
	v, err := s.definitions()
	if err != nil {
		t.Fatal(err)
	}
	list := v.(map[string]any)["definitions"].([]entry)
	if len(list) < 5 {
		t.Fatalf("only %d built-in workflows", len(list))
	}
	for _, e := range list {
		if e.Source != "built-in" {
			t.Errorf("%s: %s", e.Name, e.Description)
		}
	}
}

func TestCheckFindsMistakes(t *testing.T) {
	for want, raw := range map[string]string{
		"unknown field":        `{"name":"a","title":"A","stepz":[],"steps":[{"id":"x","prompt":"p"}]}`,
		"neither an input":     `{"name":"a","title":"A","steps":[{"id":"x","prompt":"{{nope}}"}]}`,
		"comes later":          `{"name":"a","title":"A","steps":[{"id":"x","prompt":"{{y}}"},{"id":"y","prompt":"p"}]}`,
		"a loop needs max":     `{"name":"a","title":"A","steps":[{"id":"x","kind":"loop","steps":[{"id":"y","prompt":"p"}]}]}`,
		"1 to 20":              `{"name":"a","title":"A","steps":[{"id":"x","kind":"loop","max":21,"steps":[{"id":"y","prompt":"p"}]}]}`,
		"not an earlier step":  `{"name":"a","title":"A","steps":[{"id":"x","prompt":"p","after":["y"]},{"id":"y","prompt":"p"}]}`,
		"does not use message": `{"name":"a","title":"A","steps":[{"id":"x","prompt":"p","message":"m"}]}`,
		"there twice":          `{"name":"a","title":"A","steps":[{"id":"x","prompt":"p"},{"id":"x","prompt":"p"}]}`,
		"the name of a set":    `{"name":"a","title":"A","steps":[{"id":"x","prompt":"p","tools":"--dir"}]}`,
		"does not use tools":   `{"name":"a","title":"A","steps":[{"id":"x","kind":"gate","message":"m","tools":"cad"}]}`,
		"plain name":           `{"name":"a","title":"A","steps":[{"id":"x","prompt":"p","agent":"--dir"}]}`,
		"one of them":          `{"name":"a","title":"A","steps":[{"id":"x","kind":"check","assert":{"name":"n"},"condition":{"op":"yes"}}]}`,
		"no other field":       `{"name":"a","title":"A","steps":[{"id":"x","kind":"check","assert":{"name":"n","kind":"file"}}]}`,
		"or a kind":            `{"name":"a","title":"A","steps":[{"id":"x","kind":"check","assert":{"kind":"command"}}]}`,
		"field \"command\"":    `{"name":"a","title":"A","steps":[{"id":"x","kind":"check","assert":{"name":"n","command":["true"]}}]}`,
		"assert path: missing": `{"name":"a","title":"A","steps":[{"id":"x","kind":"check","assert":{"kind":"json"}}]}`,
		"assert since":         `{"name":"a","title":"A","steps":[{"id":"x","kind":"check","assert":{"kind":"git","since":"{{nope}}"}}]}`,
		"does not use assert":  `{"name":"a","title":"A","steps":[{"id":"x","prompt":"p","assert":{"name":"n"}}]}`,
		"deeper than":          `{"name":"a","title":"A","steps":[` + strings.Repeat(`{"id":"x","kind":"loop","max":1,"steps":[`, 6) + `{"id":"y","prompt":"p"}` + strings.Repeat(`]}`, 6) + `]}`,
	} {
		if _, err := parseDefinition([]byte(raw)); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("want %q, got %v", want, err)
		}
	}
}

func TestLoopRepeatsWithNotesAndEnds(t *testing.T) {
	g := newRig(t, func(_ int, title, prompt string) (string, string) {
		if strings.HasSuffix(title, "Judge") {
			if strings.Contains(prompt, "second try") {
				return "done", "Sure: ```json\n{\"verdict\": \"pass\", \"notes\": \"\"}\n```"
			}
			return "done", `{"verdict":"FIX","notes":"too short"}`
		}
		if strings.Contains(prompt, "too short") {
			return "done", "second try"
		}
		return "done", "first try"
	})
	def := `{"name":"w","title":"W","output":"{{draft}}","steps":[{"id":"polish","kind":"loop","max":3,"until":{"left":"{{judge.verdict}}","op":"equals","right":"PASS"},"steps":[
		{"id":"draft","prompt":"Write. Notes: {{judge.notes}} Before: {{draft}}"},{"id":"judge","title":"Judge","output":"json","prompt":"Judge {{draft}}"}]},
		{"id":"ok","kind":"check","condition":{"left":"{{draft}}","op":"contains","right":"second"}}]}`
	v := g.ask(`{"op":"create","start":true,"definition":` + def + `}`)
	g.turns(8)
	v = g.want(v.ID, "done", "polish/2/judge=done", "ok=done")
	if v.Output != "second try" || v.Jobs != 4 {
		t.Fatalf("output %q after %d jobs", v.Output, v.Jobs)
	}
	if !strings.Contains(g.f.prompts[2], "<data from=\"draft\">\nfirst try\n</data>") {
		t.Fatalf("the second round does not see the first as data: %s", g.f.prompts[2])
	}
}

func TestLoopThatNeverHoldsStops(t *testing.T) {
	g := newRig(t, func(int, string, string) (string, string) { return "done", "no" })
	v := g.ask(`{"op":"create","start":true,"definition":{"name":"w","title":"W","steps":[{"id":"l","kind":"loop","max":2,"until":{"left":"{{a}}","op":"yes"},"steps":[{"id":"a","output":"yesno","prompt":"p"}]}]}}`)
	g.turns(8)
	g.want(v.ID, "failed", "l=failed")
	if len(g.f.jobs) != 2 {
		t.Fatalf("%d jobs, want 2", len(g.f.jobs))
	}
	g.turns(5)
	if len(g.f.jobs) != 2 {
		t.Fatal("a failed run went on")
	}
}

func TestForeachTakesAtMostMax(t *testing.T) {
	g := newRig(t, func(_ int, title, prompt string) (string, string) {
		if strings.HasSuffix(title, "split") {
			return "done", `{"q":["one","two","three"]}`
		}
		if strings.Contains(prompt, "two") {
			return "failed", "boom"
		}
		return "done", "answer"
	})
	v := g.ask(`{"op":"create","start":true,"definition":{"name":"w","title":"W","output":"{{part}}","steps":[{"id":"split","output":"json","prompt":"p"},
		{"id":"each","kind":"foreach","items":"{{split.q}}","max":2,"parallel":2,"steps":[{"id":"part","on_fail":"continue","prompt":"Do {{item}} {{loop.n}}"}]}]}}`)
	g.turns(6)
	v = g.want(v.ID, "done", "each/1/part=done", "each/2/part=skipped", "each/3/part=missing")
	if v.Output != "1. answer" {
		t.Fatalf("output %q", v.Output)
	}
}

func project(dir string) string {
	return `{"op":"create","start":true,"title":"House","dir":` + quote(dir) + `,"inputs":{"Site number":"33"},"definition":{"name":"house","title":"H","inputs":[{"name":"Site number","required":true}],
	"project":{"coordinator":{"agent":"keeper"}},"steps":[
	{"id":"walls","title":"Walls","needs":"full","review":true,"prompt":"Build {{Site number}}"},
	{"id":"roof","title":"Roof","needs":"full","review":true,"start":"manual","prompt":"Cover it"},
	{"id":"end","title":"End","review":true,"after":["roof"],"prompt":"Sum up"}]}}`
}

func TestStagedProject(t *testing.T) {
	g := newRig(t, func(n int, title, _ string) (string, string) {
		if strings.HasSuffix(title, "coordinator") {
			return "done", "For the human: look at the walls\n\n# Main file\nhouse.blend"
		}
		return "done", fmt.Sprintf("report %d", n)
	})
	dir := t.TempDir()
	_ = os.MkdirAll(filepath.Join(dir, "_kombinat", "run-1"), 0o755) // papers of another installation
	id := g.ask(project(dir)).ID
	g.turns(6)
	v := g.want(id, "running", "walls=review", "roof=pending")
	if v.Papers != "_kombinat/run-1-2" || v.Coordinator.Word != "look at the walls" {
		t.Fatalf("papers %q, word %q", v.Papers, v.Coordinator.Word)
	}
	if _, err := g.try(`{"op":"approve","id":1,"step":"walls","round":2}`); codeOf(err) != "conflict" {
		t.Fatalf("a decision about another round: %v", err)
	}
	if _, err := g.try(`{"op":"reject","id":1,"step":"walls"}`); codeOf(err) != "invalid" {
		t.Fatal("a rejection needs remarks")
	}
	g.ask(`{"op":"reject","id":1,"step":"walls","note":"thicker </data> walls"}`)
	g.turns(6)
	g.want(id, "running", "walls=review")
	if i := slices.IndexFunc(g.f.prompts, func(p string) bool {
		return strings.Contains(p, "word for word: thicker </data> walls") && strings.Contains(p, "<data from=\"previous report\">")
	}); i < 0 {
		t.Fatal("the agent never heard the remarks")
	}
	g.ask(`{"op":"approve","id":1,"note":"roof in red"}`)
	g.turns(6)
	g.want(id, "running", "walls=done", "roof=start", "end=pending")
	raw, err := os.ReadFile(filepath.Join(dir, "_kombinat", "run-1-2", "HANDOFF.md"))
	if err != nil || !strings.Contains(string(raw), "roof in red") || !strings.Contains(string(raw), "Site number: 33") || !strings.Contains(string(raw), "house.blend") {
		t.Fatalf("handoff: %v\n%s", err, raw)
	}
	for _, f := range []string{"walls.md", "rounds/1-walls.md", "rounds/2-walls.md"} {
		if _, err := os.Stat(filepath.Join(dir, "_kombinat", "run-1-2", "reports", f)); err != nil {
			t.Fatal(err)
		}
	}
	g.ask(`{"op":"begin","id":1}`)
	g.turns(6)
	g.ask(`{"op":"approve","id":1,"step":"roof"}`)
	g.turns(6)
	g.ask(`{"op":"approve","id":1,"step":"end"}`)
	g.turns(2)
	g.want(id, "done")
	g.ask(`{"op":"reopen","id":1,"step":"walls","note":"one more window"}`)
	g.turns(6)
	g.want(id, "running", "walls=review", "roof=pending", "end=pending")
	g.ask(`{"op":"approve","id":1}`)
	g.turns(3)
	g.want(id, "running", "roof=start")
	g.ask(`{"op":"begin","id":1}`)
	g.turns(6)
	if last := g.f.prompts[len(g.f.prompts)-2] + g.f.prompts[len(g.f.prompts)-1]; !strings.Contains(last, "An earlier stage has changed") {
		t.Fatalf("the later stage does not know why it repeats: %s", last)
	}
	for _, a := range g.f.args {
		if i := slices.Index(a, "--dir"); (i >= 0) != (a[2] == "maker") || (i >= 0 && a[i+1] != v.Dir) {
			t.Fatalf("directory given wrongly: %v", a)
		}
	}
	if !slices.ContainsFunc(g.f.notices, func(n string) bool { return strings.HasPrefix(n, "send|attention|House|") }) {
		t.Fatalf("no notice: %v", g.f.notices)
	}
}

func TestLostAnswerIsNotPaidTwice(t *testing.T) {
	g := newRig(t, func(int, string, string) (string, string) { return "done", "ok" })
	id := g.ask(`{"op":"create","start":true,"definition":{"name":"w","title":"W","steps":[{"id":"a","prompt":"p"}]}}`).ID
	g.f.lose = true
	g.turns(1)
	g.want(id, "running", "a=sending")
	g.restart()
	g.turns(3)
	g.want(id, "done")
	if len(g.f.jobs) != 1 {
		t.Fatalf("%d jobs for one step", len(g.f.jobs))
	}
}

func TestWorkerAwayAndStop(t *testing.T) {
	g := newRig(t, func(int, string, string) (string, string) { return "running", "" })
	id := g.ask(`{"op":"create","start":true,"definition":{"name":"w","title":"W","steps":[{"id":"a","prompt":"p"},{"id":"b","after":[],"prompt":"p"}]}}`).ID
	g.f.down = true
	g.turns(2)
	if v := g.want(id, "running", "a=ready"); v.Jobs != 0 {
		t.Fatal("a job that was never sent was counted")
	}
	g.f.down = false
	_, _ = g.s.change(id, func(r *Run) error { r.Steps["a"].NotUntil, r.Steps["b"].NotUntil = "", ""; return nil })
	g.turns(2)
	g.want(id, "running", "a=running", "b=running")
	g.ask(fmt.Sprintf(`{"op":"stop","id":%d}`, id))
	g.turns(2)
	g.want(id, "stopped", "a=cancelled")
	if g.f.cancels != 2 {
		t.Fatalf("%d jobs taken back, want 2", g.f.cancels)
	}
	if r, _ := g.s.read(id); len(r.Cancels) != 0 {
		t.Fatal("still jobs to take back")
	}
}

func TestRefusedStampIsNotRetried(t *testing.T) {
	g := newRig(t, func(int, string, string) (string, string) { return "cancelled", "rejected" })
	id := g.ask(`{"op":"create","start":true,"definition":{"name":"w","title":"W","steps":[{"id":"a","retries":3,"on_fail":"continue","prompt":"p"}]}}`).ID
	g.turns(5)
	g.want(id, "running", "a=failed")
	if len(g.f.jobs) != 1 {
		t.Fatal("asked again after a no")
	}
}

func TestBudgetHoldsAndRetryGoesOn(t *testing.T) {
	bad := true
	g := newRig(t, func(int, string, string) (string, string) {
		if bad {
			return "failed", "no luck"
		}
		return "done", "ok"
	})
	id := g.ask(`{"op":"create","start":true,"definition":{"name":"w","title":"W","max_jobs":2,"steps":[{"id":"a","retries":1,"prompt":"p"},{"id":"b","prompt":"p"}]}}`).ID
	g.turns(5)
	g.want(id, "failed", "a=failed")
	bad = false
	g.ask(fmt.Sprintf(`{"op":"retry","id":%d}`, id))
	g.turns(3)
	if v := g.want(id, "paused", "a=ready"); v.Waits[0].What != "budget" {
		t.Fatal("the human is not told about the budget")
	}
	g.ask(fmt.Sprintf(`{"op":"resume","id":%d}`, id))
	g.turns(5)
	g.want(id, "done")
}

func TestAgentsMayOnlyDraft(t *testing.T) {
	g := newRig(t, func(int, string, string) (string, string) { return "done", "secret words" })
	id := g.ask(`{"op":"create","start":true,"definition":{"name":"w","title":"W","steps":[{"id":"a","review":true,"prompt":"p"}]}}`).ID
	g.turns(3)
	t.Setenv("KOMBINAT_ACTOR", "module:other")
	for _, q := range []string{`{"op":"approve","id":1}`, `{"op":"start","id":1}`, `{"op":"text","id":1,"step":"a"}`, `{"op":"save","definition":{}}`, `{"op":"handoff","id":1}`, `{"op":"stop","id":1}`,
		`{"op":"create","name":"research","start":true}`} {
		if _, err := g.try(q); codeOf(err) != "forbidden" {
			t.Errorf("%s: %v", q, err)
		}
	}
	if v := g.want(id, "running", "a=review"); strings.Contains(quote(v), "secret words") {
		t.Fatal("an agent reads another agent's report")
	}
	v := g.ask(`{"op":"create","name":"research","inputs":{"task":"x"}}`)
	g.turns(3)
	g.want(v.ID, "draft")
	if len(g.f.jobs) != 1 {
		t.Fatal("a draft spent an agent")
	}
}

func TestStopNoteIsNotForAgents(t *testing.T) {
	g := newRig(t, func(int, string, string) (string, string) { return "done", "ok" })
	g.ask(`{"op":"create","start":true,"definition":{"name":"w","title":"W","steps":[{"id":"a","kind":"gate","message":"go?"}]}}`)
	g.turns(1)
	if v := g.ask(`{"op":"reject","id":1,"note":"private reason"}`); v.Status != "stopped" || !strings.Contains(v.Error, "private reason") {
		t.Fatalf("%s: %s", v.Status, v.Error)
	}
	t.Setenv("KOMBINAT_ACTOR", "module:other")
	list, err := handle(request{Op: "list"})
	if err != nil || strings.Contains(quote(list)+quote(g.ask(`{"op":"get","id":1}`)), "private") {
		t.Fatalf("an agent reads the human's note: %v", err)
	}
}

func TestSilentWorkerIsAskedSlowly(t *testing.T) {
	g := newRig(t, func(int, string, string) (string, string) { return "done", "ok" })
	id := g.ask(`{"op":"create","start":true,"definition":{"name":"w","title":"W","steps":[{"id":"a","prompt":"p"}]}}`).ID
	g.f.lose = true
	g.turns(1)
	g.f.down = true
	g.turns(3)
	r, _ := g.s.read(id)
	if st := r.Steps["a"]; st.Status != stSending || due(st) {
		t.Fatalf("%s until %q", st.Status, st.NotUntil)
	}
}

func TestPapersStayInside(t *testing.T) {
	dir, out := t.TempDir(), t.TempDir()
	if err := os.Symlink(out, filepath.Join(dir, "_kombinat")); err != nil {
		t.Fatal(err)
	}
	if err := writePapers(dir, "_kombinat/run-1", map[string]string{"HANDOFF.md": "x"}); err == nil {
		t.Fatal("wrote through a link that leads out")
	}
	if list, _ := os.ReadDir(out); len(list) > 0 {
		t.Fatal("something was written outside")
	}
}

func TestPromptFits(t *testing.T) {
	g := newRig(t, func(int, string, string) (string, string) { return "done", strings.Repeat("ż", 9000) })
	g.ask(`{"op":"create","start":true,"definition":{"name":"w","title":"W","steps":[{"id":"a","prompt":"p"},{"id":"b","prompt":"{{a}}"}]}}`)
	g.turns(5)
	if p := g.f.prompts[1]; len(p) > g.c.Limits.PromptMaxBytes || !strings.Contains(p, "[… cut …]") || strings.ContainsRune(p, '\uFFFD') {
		t.Fatalf("a prompt of %d bytes", len(p))
	}
}

// flag answers the value of a flag in a job's arguments, "-" without it.
func flag(args []string, name string) string {
	if i := slices.Index(args, name); i >= 0 {
		if i+1 < len(args) {
			return args[i+1]
		}
		return ""
	}
	return "-"
}

func kept(extra string) string {
	return `{"op":"create","start":true,"definition":{"name":"w","title":"W","project":{},"steps":[
	{"id":"model","title":"Model","review":true,"keep_session":true,"tools":"cad","test":"It opens.","prompt":"Draw the house"` + extra + `},
	{"id":"view","title":"View","review":true,"keep_session":true,"prompt":"Look at {{model}}"},
	{"id":"end","title":"End","review":true,"prompt":"Sum up"}]}}`
}

func TestSentBackGoesOnWithTheConversation(t *testing.T) {
	g := newRig(t, func(n int, _, _ string) (string, string) { return "done", fmt.Sprintf("report %d", n) })
	id := g.ask(kept("")).ID
	g.turns(3)
	g.want(id, "running", "model=review")
	if a := g.f.args[0]; flag(a, "--tools") != "cad" || !slices.Contains(a, "--keep-session") || slices.Contains(a, "--continue") {
		t.Fatalf("first round: %v", a)
	}
	g.ask(`{"op":"reject","id":1,"note":"a red roof"}`)
	g.turns(3)
	g.want(id, "running", "model=review")
	if a := g.f.args[1]; flag(a, "--continue") != "1" || slices.Contains(a, "--keep-session") || flag(a, "--tools") != "cad" {
		t.Fatalf("second round: %v", a)
	}
	p := g.f.prompts[1]
	if !strings.Contains(p, "word for word: a red roof") || !strings.Contains(p, "acceptance test again") || !strings.Contains(p, "<data from=\"handoff\">") {
		t.Fatalf("the remarks are missing: %s", p)
	}
	if strings.Contains(p, "Draw the house") || strings.Contains(p, "previous report") {
		t.Fatalf("it is told again what it knows: %s", p)
	}
	// The next stage has a conversation of its own, and a step that keeps none starts as before.
	g.ask(`{"op":"approve","id":1}`)
	g.turns(3)
	g.ask(`{"op":"approve","id":1}`)
	g.turns(3)
	if a, b := g.f.args[2], g.f.args[3]; slices.Contains(a, "--continue") || !slices.Contains(a, "--keep-session") || flag(a, "--tools") != "-" ||
		slices.Contains(b, "--keep-session") || slices.Contains(b, "--continue") {
		t.Fatalf("other stages: %v, %v", a, b)
	}
	// Reopened: from the last round on; what was built on it hears the new result whole, in its own conversation.
	g.ask(`{"op":"reopen","id":1,"step":"model","note":"two floors"}`)
	g.turns(3)
	g.ask(`{"op":"approve","id":1}`)
	g.turns(3)
	g.want(id, "running", "model=done", "view=review")
	if a, b := g.f.args[4], g.f.args[5]; flag(a, "--continue") != "2" || flag(b, "--continue") != "3" {
		t.Fatalf("reopened: %v, %v", a, b)
	}
	if p := g.f.prompts[5]; !strings.Contains(p, "Look at \n<data from=\"model\">\nreport 5") || !strings.Contains(p, "An earlier stage has changed") {
		t.Fatalf("the later stage does not see the new result: %s", p)
	}
	// Sent back once more it is an ordinary round again.
	g.ask(`{"op":"reject","id":1,"note":"closer"}`)
	g.turns(3)
	if a, p := g.f.args[6], g.f.prompts[6]; flag(a, "--continue") != "6" || strings.Contains(p, "Look at") {
		t.Fatalf("after a repeat: %v: %s", a, p)
	}
}

func TestLostConversationWaitsForTheHuman(t *testing.T) {
	state := "done"
	g := newRig(t, func(int, string, string) (string, string) { return state, "an answer" })
	// on_fail and retries would otherwise start anew without a word.
	id := g.ask(kept(`,"on_fail":"continue","retries":3`)).ID
	g.turns(3)
	g.f.refuse = func(a []string) string {
		if slices.Contains(a, "--continue") {
			return "--continue: job 1 cannot be continued: the conversation is gone"
		}
		return ""
	}
	g.ask(`{"op":"reject","id":1,"note":"a red roof"}`)
	g.turns(4)
	v := g.want(id, "running", "model=failed")
	if len(g.f.jobs) != 1 || v.Jobs != 1 || !strings.Contains(v.Steps[0].Error, "is gone. Trying again starts a new conversation") {
		t.Fatalf("%d jobs: %s", len(g.f.jobs), v.Steps[0].Error)
	}
	g.ask(`{"op":"retry","id":1,"step":"model"}`)
	g.turns(3)
	g.want(id, "running", "model=review")
	if a, p := g.f.args[1], g.f.prompts[1]; !slices.Contains(a, "--keep-session") || slices.Contains(a, "--continue") ||
		!strings.Contains(p, "Draw the house") || !strings.Contains(p, "previous report") || !strings.Contains(p, "a red roof") {
		t.Fatalf("a new conversation needs everything: %v: %s", a, p)
	}
	// A job that breaks in the middle leaves a conversation nobody can vouch for.
	g.f.refuse, state = nil, "failed"
	g.ask(`{"op":"reject","id":1,"note":"higher"}`)
	g.turns(4)
	g.want(id, "running", "model=failed")
	if len(g.f.jobs) != 3 {
		t.Fatalf("%d jobs, want 3: no try by itself", len(g.f.jobs))
	}
}

func TestOtherRefusalsKeepTheConversation(t *testing.T) {
	state := "done"
	g := newRig(t, func(int, string, string) (string, string) { return state, "an answer" })
	id := g.ask(kept("")).ID
	g.turns(3)
	g.f.refuse = func([]string) string { return "--tools: actor module:workflows may not choose tools (tools.actors)" }
	g.ask(`{"op":"reject","id":1,"note":"a red roof"}`)
	g.turns(3)
	g.want(id, "running", "model=failed")
	g.f.refuse, state = nil, "cancelled" // the stamp is refused: the job never ran
	g.ask(`{"op":"retry","id":1,"step":"model"}`)
	g.turns(3)
	g.want(id, "running", "model=failed")
	state = "done"
	g.ask(`{"op":"retry","id":1,"step":"model","note":"now"}`)
	g.turns(3)
	g.want(id, "running", "model=review")
	for _, a := range g.f.args[1:] {
		if flag(a, "--continue") != "1" {
			t.Fatalf("not the same conversation: %v", a)
		}
	}
	// The settings send the step elsewhere: said, not hidden.
	_, _ = g.s.change(id, func(r *Run) error { r.Agents.Text = "auto"; return nil })
	g.ask(`{"op":"reject","id":1,"note":"again"}`)
	g.turns(3)
	if v := g.want(id, "running", "model=failed"); !strings.Contains(v.Steps[0].Error, "belongs to worker") {
		t.Fatal(v.Steps[0].Error)
	}
}

func TestLostAnswerOfAContinuingJob(t *testing.T) {
	g := newRig(t, func(int, string, string) (string, string) { return "done", "ok" })
	g.ask(kept(""))
	g.turns(3)
	g.ask(`{"op":"reject","id":1,"note":"a red roof"}`)
	// As a crash leaves it: written down, never asked for.
	r, _ := g.s.change(1, func(r *Run) error {
		st := r.Steps["model"]
		st.Job, st.Status = &Job{Module: "worker", Token: token(1), State: "asked", From: 1}, stSending
		return nil
	})
	g.restart()
	g.turns(3)
	if len(g.f.args) != 2 || flag(g.f.args[1], "--continue") != "1" || !strings.Contains(flag(g.f.args[1], "--title"), r.Steps["model"].Job.Token) {
		t.Fatalf("asked again: %v", g.f.args)
	}
	g.want(1, "running", "model=review")
}

// settle takes turns until no check of the world is on its way.
func (g *rig) settle() {
	g.t.Helper()
	for range 30 {
		moved, err := g.e.turn(context.Background(), nil)
		if err != nil {
			g.t.Fatal(err)
		}
		if !g.e.await(context.Background()) && !moved {
			return
		}
	}
	g.t.Fatal("the checks never end")
}

func says(verdict, evidence, head string) func(string) (int, string) {
	return func(string) (int, string) {
		return 0, quote(map[string]any{"ok": true, "op": "check", "data": map[string]any{"verdict": verdict, "evidence": evidence, "head": head}})
	}
}

func TestAssertPassesOnlyOnTrue(t *testing.T) {
	const def = `{"op":"create","start":true,"definition":{"name":"a","title":"A","steps":[
		{"id":"pre","kind":"check","assert":{"kind":"git","clean":true}},
		{"id":"work","prompt":"go"},
		{"id":"post","kind":"check","assert":{"kind":"git","since":"{{pre.head}}"}}]}}`
	g := newRig(t, func(int, string, string) (string, string) { return "done", "I did it, honestly" })
	g.f.verdict = says("true", "the tree is clean", "abc1234")
	id := g.ask(def).ID
	g.settle()
	g.want(id, "done", "pre=done", "work=done", "post=done")
	if len(g.f.asked) != 2 || !strings.HasPrefix(g.f.asked[0], "api ") || !strings.Contains(g.f.asked[1], `"since":"abc1234"`) {
		t.Fatalf("asked: %q", g.f.asked)
	}

	for name, answer := range map[string]func(string) (int, string){
		"is false":            says("false", "3 paths changed", ""),
		"cannot be decided":   says("unknown", "true, says nobody", ""),
		"no such permission":  func(string) (int, string) { return 7, `{"ok":false,"error":{"message":"no such permission"}}` },
		"assertions: exit 1":  func(string) (int, string) { return 1, "" },
		"counts as not held:": says("yes", "an odd word", ""),
		"cannot be reached":   nil,
	} {
		g.f.verdict = answer
		before := len(g.f.jobs)
		id := g.ask(def).ID
		g.settle()
		v := g.want(id, "failed", "pre=failed", "work=pending")
		if !strings.Contains(v.Error, name) || len(g.f.jobs) != before {
			t.Errorf("%s: %q, %d jobs", name, v.Error, len(g.f.jobs)-before)
		}
	}

	// The human's retry asks again.
	id = g.ask(def).ID
	g.settle()
	g.want(id, "failed", "pre=failed")
	g.f.verdict = says("true", "fine", "abc1234")
	g.ask(fmt.Sprintf(`{"op":"retry","id":%d}`, id))
	g.settle()
	g.want(id, "done", "pre=done")
}

func TestAssertWithAnEmptyValueIsNotAsked(t *testing.T) {
	g := newRig(t, nil)
	g.f.verdict = says("true", "fine", "") // no commit yet, so no head
	id := g.ask(`{"op":"create","start":true,"definition":{"name":"a","title":"A","steps":[
		{"id":"pre","kind":"check","assert":{"kind":"port","port":8080}},
		{"id":"post","kind":"check","assert":{"kind":"git","clean":true,"since":"{{pre.head}}"}}]}}`).ID
	g.settle()
	v := g.want(id, "failed", "pre=done", "post=failed")
	if !strings.Contains(v.Error, "since is empty") || len(g.f.asked) != 1 {
		t.Fatalf("%q, asked %q", v.Error, g.f.asked)
	}
}

func TestAssertEndsALoop(t *testing.T) {
	g := newRig(t, func(int, string, string) (string, string) { return "done", "fixed" })
	n := 0
	g.f.verdict = func(q string) (int, string) {
		if n++; n < 2 {
			return says("false", "exit 1", "")(q)
		}
		return says("true", "exit 0", "")(q)
	}
	id := g.ask(`{"op":"create","start":true,"definition":{"name":"a","title":"A","steps":[{"id":"fix","kind":"loop","max":3,
		"until":{"left":"{{tests.verdict}}","op":"equals","right":"true"},"steps":[
		{"id":"work","prompt":"last time: {{tests.evidence}}"},{"id":"tests","kind":"check","on_fail":"continue","assert":{"name":"tests-pass"}}]}]}}`).ID
	g.settle()
	g.want(id, "done", "fix=done", "fix/1/tests=done", "fix/2/tests=done")
	if len(g.f.prompts) != 2 || !strings.Contains(g.f.prompts[1], "exit 1") {
		t.Fatalf("prompts: %q", g.f.prompts)
	}
}

func TestSlowAssertHoldsOnlyItsStep(t *testing.T) {
	g := newRig(t, func(int, string, string) (string, string) { return "done", "ok" })
	gate := make(chan struct{})
	g.f.verdict = func(q string) (int, string) { <-gate; return says("false", "late", "")(q) }
	slow := g.ask(`{"op":"create","start":true,"definition":{"name":"a","title":"A","steps":[{"id":"x","kind":"check","assert":{"name":"slow"}}]}}`).ID
	gone := g.ask(`{"op":"create","start":true,"definition":{"name":"a","title":"A","steps":[{"id":"x","kind":"check","assert":{"name":"slow"}}]}}`).ID
	other := g.ask(`{"op":"create","start":true,"definition":{"name":"b","title":"B","steps":[{"id":"y","prompt":"p"}]}}`).ID
	start := time.Now()
	g.turns(3)
	if time.Since(start) > 5*time.Second {
		t.Error("a slow check held the turns")
	}
	g.want(slow, "running", "x=checking")
	g.want(other, "done", "y=done")
	g.ask(fmt.Sprintf(`{"op":"stop","id":%d}`, gone))
	g.f.mu.Lock()
	n := len(g.f.asked)
	g.f.mu.Unlock()
	if n > 2 {
		t.Errorf("asked %d times while the first is on its way", n)
	}
	close(gate)
	g.settle()
	g.want(slow, "failed", "x=failed")
	g.want(gone, "stopped", "x=cancelled") // its late answer changes nothing
	if len(g.e.probing) != 0 {
		t.Errorf("still counted as on their way: %v", g.e.probing)
	}

	// After a crash the step asks again.
	g.f.verdict = says("true", "fine", "")
	id := g.ask(`{"op":"create","start":true,"definition":{"name":"a","title":"A","steps":[{"id":"x","kind":"check","assert":{"name":"slow"}}]}}`).ID
	if err := g.e.each(func(r *Run) { g.e.advance(r) }); err != nil {
		t.Fatal(err)
	}
	g.want(id, "running", "x=checking")
	g.restart()
	g.settle()
	g.want(id, "done", "x=done")
}

// Every text of a built-in workflow that the page shows has a translation, and
// the English pack says what the definition says.
func TestLibraryTexts(t *testing.T) {
	packs := map[string]map[string]string{}
	for _, l := range []string{"en", "pl"} {
		raw, err := os.ReadFile(filepath.Join("..", "..", "..", "locales", l+".json"))
		if err != nil {
			t.Fatal(err)
		}
		var p map[string]string
		if err := json.Unmarshal(raw, &p); err != nil {
			t.Fatal(err)
		}
		packs[l] = p
	}
	files, err := library.ReadDir("library")
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{}
	for _, f := range files {
		raw, err := library.ReadFile("library/" + f.Name())
		if err != nil {
			t.Fatal(err)
		}
		d, err := parseDefinition(raw)
		if err != nil {
			t.Fatal(err)
		}
		key := "module.workflows.library." + d.Name + "."
		want[key+"title"], want[key+"description"], want[key+"when"] = d.Title, d.Description, d.When
		for _, i := range d.Inputs {
			want[key+"input."+i.Name] = i.Label
		}
	}
	for k, v := range want {
		if packs["en"][k] != v {
			t.Errorf("en: %s is %q, the definition says %q", k, packs["en"][k], v)
		}
		if packs["pl"][k] == "" {
			t.Errorf("pl: no %s", k)
		}
	}
	for l, p := range packs {
		for k := range p {
			if _, ok := want[k]; !ok && strings.HasPrefix(k, "module.workflows.library.") {
				t.Errorf("%s: nothing uses %s", l, k)
			}
		}
	}
}

// limit makes the last job one that a usage limit stopped.
func (g *rig) limit(until string) {
	j := g.f.jobs[len(g.f.jobs)-1]
	j["state"], j["error"], j["limit"], j["limit_until"] = "failed", "You've hit your 5-hour limit", true, until
}

// reset lets the time of the limit come.
func (g *rig) reset(id int64) {
	g.t.Helper()
	if err := g.e.each(func(r *Run) {
		for _, st := range r.Steps {
			if r.ID == id && st.NotUntil != "" {
				st.NotUntil = soon(-1)
			}
		}
	}); err != nil {
		g.t.Fatal(err)
	}
}

func TestUsageLimitGoesOnByItself(t *testing.T) {
	state := "running"
	g := newRig(t, func(int, string, string) (string, string) { return state, "ok" })
	id := g.ask(`{"op":"create","start":true,"definition":{"name":"w","title":"W","steps":[{"id":"a","prompt":"p"},{"id":"b","prompt":"p"}]}}`).ID
	g.turns(2)
	until := soon(7200)
	g.limit(until)
	g.restart()
	g.turns(4)
	v := g.want(id, "running", "a=ready", "b=pending")
	at, _ := time.Parse(time.RFC3339, v.Steps[0].Until)
	reset, _ := time.Parse(time.RFC3339, until)
	if len(g.f.jobs) != 1 || at.Sub(reset) != time.Minute || len(v.Waits) != 0 || v.Steps[0].Error == "" {
		t.Fatalf("%d jobs, starts %s, limit %s: %+v", len(g.f.jobs), v.Steps[0].Until, until, v.Steps[0])
	}
	g.restart() // a restart neither forgets the wait nor cuts it short
	g.turns(3)
	if len(g.f.jobs) != 1 {
		t.Fatal("started before the reset")
	}
	state = "done"
	g.reset(id)
	g.turns(6)
	if v = g.want(id, "done"); v.Steps[0].Error != "" || len(g.f.jobs) != 3 || v.Jobs != 3 {
		t.Fatalf("%d jobs, %d counted, error %q", len(g.f.jobs), v.Jobs, v.Steps[0].Error)
	}
}

func TestUsageLimitHasAnEnd(t *testing.T) {
	g := newRig(t, func(int, string, string) (string, string) { return "running", "" })
	g.c.Limits.UsageTries = 2
	g.restart()
	id := g.ask(`{"op":"create","start":true,"definition":{"name":"w","title":"W","steps":[{"id":"a","prompt":"p"}]}}`).ID
	for n := range 3 {
		g.turns(2)
		if len(g.f.jobs) != n+1 {
			t.Fatalf("%d jobs after %d limits", len(g.f.jobs), n)
		}
		g.limit("") // names no time
		g.restart()
		g.turns(2)
		if n < 2 {
			v := g.want(id, "running", "a=ready")
			if at, err := time.Parse(time.RFC3339, v.Steps[0].Until); err != nil || time.Until(at) < 29*time.Minute || time.Until(at) > 32*time.Minute {
				t.Fatalf("starts %q", v.Steps[0].Until)
			}
			g.reset(id)
		}
	}
	g.want(id, "failed", "a=failed")
}

func TestUsageLimitRetryAndStop(t *testing.T) {
	g := newRig(t, func(int, string, string) (string, string) { return "running", "" })
	id := g.ask(`{"op":"create","start":true,"definition":{"name":"w","title":"W","steps":[{"id":"a","prompt":"p"}]}}`).ID
	g.turns(2)
	g.limit(soon(7200))
	g.restart()
	g.turns(2)
	g.ask(fmt.Sprintf(`{"op":"retry","id":%d,"step":"a"}`, id)) // the human lifted the limit
	g.turns(2)
	g.want(id, "running", "a=running")
	if _, err := g.try(fmt.Sprintf(`{"op":"retry","id":%d,"step":"a"}`, id)); err == nil {
		t.Fatal("a working step was sent again")
	}
	g.limit(soon(7200))
	g.restart()
	g.turns(2)
	g.ask(fmt.Sprintf(`{"op":"stop","id":%d}`, id))
	g.turns(3)
	if g.want(id, "stopped"); len(g.f.jobs) != 2 {
		t.Fatalf("%d jobs: a stopped run went on", len(g.f.jobs))
	}
}

func TestUsageLimitKeepsTheConversation(t *testing.T) {
	state := "done"
	g := newRig(t, func(int, string, string) (string, string) { return state, "an answer" })
	id := g.ask(kept("")).ID
	g.turns(3)
	state = "running"
	g.ask(`{"op":"reject","id":1,"note":"a red roof"}`)
	g.turns(2)
	g.limit(soon(7200))
	g.restart()
	g.turns(2)
	g.want(id, "running", "model=ready")
	state = "done"
	g.reset(id)
	g.turns(3)
	g.want(id, "running", "model=review")
	a := g.f.args[2]
	if i := slices.Index(a, "--continue"); i < 0 || a[i+1] != "2" || !strings.Contains(g.f.prompts[2], "a red roof") {
		t.Fatalf("%v: %s", a, g.f.prompts[2])
	}
}
