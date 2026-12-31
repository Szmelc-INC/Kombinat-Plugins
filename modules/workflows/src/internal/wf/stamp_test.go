package wf

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// stamps stands in for the worker's approvals of whole runs, and refuses jobs
// that name one which does not cover them.
type stamps struct {
	list  []*workerStamp
	plans []stampPlan
	ends  int
	off   string            // why it gives none
	cover map[string]string // step → cover, when it is not "run"
	picky string            // why it refuses every job, though the approval stands
	down  bool
}

func (s *stamps) last() *workerStamp { return s.list[len(s.list)-1] }

func (s *stamps) end(how, why string) {
	x := s.last()
	x.State, x.End, x.Reason = "ended", how, why
}

func (s *stamps) approve() {
	x := s.last()
	x.State, x.Until = stampActive, time.Now().Add(time.Hour).UTC().Format(time.RFC3339)
}

func (s *stamps) answer(args []string, stdin string) (exit int, stdout, stderr string) {
	if s.down {
		return 1, "", "worker: the store is locked"
	}
	switch args[0] {
	case "ask":
		if s.off != "" {
			return 5, "", "worker: " + s.off
		}
		var p stampPlan
		if err := json.Unmarshal([]byte(stdin), &p); err != nil {
			return 2, "", err.Error()
		}
		s.plans = append(s.plans, p)
		if len(s.list) == 0 || s.last().State == "ended" || (len(s.plans) > 1 && quote(p.Steps) != quote(s.plans[len(s.plans)-2].Steps)) {
			if len(s.list) > 0 && s.last().State != "ended" {
				s.end("replaced", "another one")
			}
			s.list = append(s.list, &workerStamp{ID: int64(len(s.list) + 41), State: stampPending, MaxJobs: p.MaxJobs})
		}
		steps := []map[string]string{}
		for _, x := range p.Steps {
			how := s.cover[x.ID]
			if how == "" {
				how = map[bool]string{true: "own", false: "run"}[x.Agent == ""]
			}
			steps = append(steps, map[string]string{"id": x.ID, "cover": how})
		}
		return 0, quote(map[string]any{"stamp": s.last(), "steps": steps}), ""
	case "show":
		for _, x := range s.list {
			if strconv.FormatInt(x.ID, 10) == args[1] {
				return 0, quote(x), ""
			}
		}
		return 3, "", "worker: no such approval"
	case "end":
		s.ends++
		if len(s.list) > 0 && s.last().State != "ended" {
			s.end("taken", "taken back by module:workflows: "+args[4])
		}
		return 0, `{"ended":[]}`, ""
	}
	return 2, "", "worker: unknown command"
}

func (s *stamps) refuse(args []string) string {
	i := slices.Index(args, "--run-stamp")
	if i < 0 {
		return ""
	}
	x := s.last()
	if s.picky != "" {
		return s.picky
	}
	if x.State != stampActive || strconv.FormatInt(x.ID, 10) != args[i+1] {
		return "the approval of run " + args[i+3] + " does not cover this job: " + x.State
	}
	return ""
}

func stampRig(t *testing.T, answer func(int, string, string) (string, string)) (*rig, *stamps) {
	t.Helper()
	t.Chdir("../../..") // the module runs in its own directory, where its texts are
	g, s := newRig(t, answer), &stamps{}
	g.f.stamps, g.f.refuse, g.f.refusal = s.answer, s.refuse, 6
	g.setting(true)
	return g, s
}

// setting turns the approval of whole runs on or off, with a new engine.
func (g *rig) setting(on bool) {
	g.t.Setenv("KOMBINAT_CONFIG", fmt.Sprintf(`{"agents":{"text":"thinker","full":"maker"},"output":{"locale":"pl"},"gates":{"run_stamp":%t}}`, on))
	c, err := loadConfig()
	if err != nil {
		g.t.Fatal(err)
	}
	g.c = c
	g.restart()
}

// serve puts the fake worker on a bus of its own, for the calls that an op makes by itself.
func (g *rig) serve() {
	sock := filepath.Join(g.t.TempDir(), "bus")
	l, err := net.Listen("unix", sock)
	if err != nil {
		g.t.Fatal(err)
	}
	srv := &http.Server{Handler: g.f}
	go func() { _ = srv.Serve(l) }()
	g.t.Cleanup(func() { _ = srv.Close() })
	g.t.Setenv("KOMBINAT_BUS", sock)
}

func fine(int, string, string) (string, string) { return "done", "ok" }

func stages(dir string) string {
	return `{"op":"create","start":true,"title":"Garden","dir":` + quote(dir) + `,"definition":{"name":"garden","title":"G","max_jobs":9,"steps":[
	{"id":"plan","title":"Plan","needs":"full","model":"opus","effort":"max","review":true,"prompt":"p"},
	{"id":"dig","kind":"loop","max":2,"steps":[{"id":"hole","title":"Hole","tools":"cad","prompt":"p"}]},
	{"id":"look","title":"Look","agent":"auto","prompt":"p"}]}}`
}

// one fails the test unless every job so far went under this approval as this step.
func (g *rig) under(jobs int, want ...string) {
	g.t.Helper()
	got := []string{}
	for _, a := range g.f.args {
		if i := slices.Index(a, "--run-stamp"); i >= 0 {
			got = append(got, strings.Join(a[i+1:], " "))
		}
	}
	if len(g.f.jobs) != jobs || !slices.Equal(got, want) {
		g.t.Fatalf("%d jobs, under approvals %q; want %d, %q", len(g.f.jobs), got, jobs, want)
	}
}

func TestOneApprovalForTheWholeRun(t *testing.T) {
	g, s := stampRig(t, fine)
	dir := t.TempDir()
	id := g.ask(stages(dir)).ID
	g.turns(3)
	v := g.want(id, "running", "plan=ready")
	if len(g.f.jobs) != 0 || len(s.plans) != 1 || v.Jobs != 0 || len(v.Waits) != 1 || v.Waits[0] != (Wait{What: "stamp", Stamp: 41}) {
		t.Fatalf("before the stamp: %d jobs, %d requests, %+v", len(g.f.jobs), len(s.plans), v.Waits)
	}
	want := stampPlan{Run: "1", Title: "Garden", MaxJobs: 9, Locale: "pl", Steps: []stampStep{
		{ID: "plan", Title: "Plan", Agent: "maker", Model: "opus", Effort: "max", Dir: v.Dir},
		{ID: "hole", Title: "Hole", Agent: "thinker", Tools: "cad"},
		{ID: "look", Title: "Look"}}}
	if quote(s.plans[0]) != quote(want) {
		t.Fatalf("what the human is asked:\n%s\nwant\n%s", quote(s.plans[0]), quote(want))
	}
	s.approve()
	g.turns(4)
	g.want(id, "running", "plan=review")
	g.under(1, "41 --run 1 --step plan")
	// Sent back with remarks, and the next stages, a loop among them: no further question.
	g.ask(`{"op":"reject","id":1,"note":"deeper"}`)
	g.turns(3)
	g.ask(`{"op":"approve","id":1}`)
	g.turns(9)
	v = g.want(id, "done", "dig/1/hole=done", "dig/2/hole=done", "look=done")
	g.under(5, "41 --run 1 --step plan", "41 --run 1 --step plan", "41 --run 1 --step hole", "41 --run 1 --step hole")
	if len(s.plans) != 1 || v.Stamp != nil || s.last().End != "taken" {
		t.Fatalf("%d requests; at the end %+v, at the worker %+v", len(s.plans), v.Stamp, s.last())
	}
	if last := g.f.args[4]; last[2] != "auto" {
		t.Fatalf("an agent that somebody picks goes on as before: %v", last)
	}
}

func TestWithoutTheSettingNothingChanges(t *testing.T) {
	g, s := stampRig(t, fine)
	g.setting(false)
	id := g.ask(stages(t.TempDir())).ID
	g.turns(4)
	v := g.want(id, "running", "plan=review")
	g.under(1)
	if len(s.plans)+len(s.list)+s.ends != 0 || v.Stamp != nil {
		t.Fatal("the worker heard of an approval nobody asked for")
	}
}

// A run that was started before the setting, and stands at a failed step, is covered from its retry on.
func TestARunThatStartedBefore(t *testing.T) {
	g, s := stampRig(t, fine)
	g.setting(false)
	g.f.refuse = func([]string) string { return "--dir: outside workdir.roots" }
	g.f.refusal = 5
	id := g.ask(stages(t.TempDir())).ID
	g.turns(2)
	g.want(id, "running", "plan=failed")
	g.f.refuse, g.f.refusal = s.refuse, 6
	g.setting(true)
	g.turns(3)
	if v := g.want(id, "running", "plan=failed"); len(s.plans) != 0 || v.Stamp != nil {
		t.Fatal("asked with nothing to send")
	}
	g.ask(`{"op":"retry","id":1}`)
	g.turns(2)
	if v := g.want(id, "running", "plan=ready"); v.Waits[0].What != "stamp" || len(s.plans) != 1 {
		t.Fatalf("the retry asks for the run: %+v", v.Waits)
	}
	s.approve()
	g.turns(3)
	g.want(id, "running", "plan=review")
	g.under(1, "41 --run 1 --step plan")
}

func TestARefusedApprovalPausesTheRun(t *testing.T) {
	g, s := stampRig(t, fine)
	id := g.ask(stages(t.TempDir())).ID
	g.turns(2)
	s.end("refused", "refused: za dużo naraz")
	g.turns(5)
	v := g.want(id, "paused", "plan=ready")
	if v.Error != "Nie ma zgody na ten przebieg: za dużo naraz. Wznowienie zapyta jeszcze raz." || len(s.plans) != 1 || len(g.f.jobs) != 0 {
		t.Fatalf("after a no: %q, %d requests, %d jobs", v.Error, len(s.plans), len(g.f.jobs))
	}
	if !slices.ContainsFunc(g.f.notices, func(n string) bool { return strings.HasPrefix(n, "send|attention|Garden|Przepływ nie ma zgody") }) {
		t.Fatalf("no notice: %v", g.f.notices)
	}
	t.Setenv("KOMBINAT_ACTOR", "module:other")
	if list, err := handle(request{Op: "list"}); err != nil || strings.Contains(quote(list)+quote(g.ask(`{"op":"get","id":1}`)), "za dużo") {
		t.Fatalf("an agent reads the human's reason: %v", err)
	}
	t.Setenv("KOMBINAT_ACTOR", "")
	g.ask(`{"op":"resume","id":1}`)
	g.turns(2)
	if g.want(id, "running", "plan=ready"); len(s.plans) != 2 || s.last().ID != 42 {
		t.Fatal("only the human's resume asks again")
	}
}

// The approval ends while a job still waits for a place: the job never ran, so its step is not failed and nothing is paid.
func TestAnApprovalThatEndsUnderAJob(t *testing.T) {
	for how, want := range map[string]string{"taken": "paused", "time": "running"} {
		t.Run(how, func(t *testing.T) {
			g, s := stampRig(t, func(int, string, string) (string, string) { return "queued", "" })
			id := g.ask(stages(t.TempDir())).ID
			g.turns(2)
			s.approve()
			g.turns(2)
			g.want(id, "running", "plan=running")
			s.end(how, "taken back by cli: enough")
			g.f.jobs[0]["state"], g.f.jobs[0]["stamp_ended"] = "cancelled", true
			g.turns(3)
			v := g.want(id, want, "plan=ready")
			if v.Jobs != 0 || len(g.f.jobs) != 1 {
				t.Fatalf("%d jobs counted, %d sent", v.Jobs, len(g.f.jobs))
			}
			if again := len(s.plans) == 2 && len(v.Waits) == 1; again != (how == "time") {
				t.Fatalf("%d requests, waits %+v", len(s.plans), v.Waits)
			}
			if how == "taken" && v.Error != "Zgoda na ten przebieg została odwołana: enough. Po wznowieniu przebieg poprosi o nową." {
				t.Fatal(v.Error)
			}
		})
	}
}

// The worker refuses a job: its time is over, its jobs are used up, or an agent changed. The run asks once more and goes on.
func TestAnApprovalThatNoLongerCovers(t *testing.T) {
	g, s := stampRig(t, fine)
	id := g.ask(stages(t.TempDir())).ID
	g.turns(2)
	s.approve()
	g.turns(3)
	s.end("time", "its time is over")
	g.ask(`{"op":"approve","id":1}`)
	g.turns(4)
	v := g.want(id, "running", "dig/1/hole=ready")
	if v.Jobs != 1 || len(s.plans) != 2 || s.last().ID != 42 || s.plans[1].MaxJobs != 8 {
		t.Fatalf("%d jobs counted, %d requests, the last for %d jobs", v.Jobs, len(s.plans), s.plans[len(s.plans)-1].MaxJobs)
	}
	s.approve()
	g.turns(9)
	g.want(id, "done")
	g.under(4, "41 --run 1 --step plan", "42 --run 1 --step hole", "42 --run 1 --step hole")
}

// It stands, and still every job under it is refused: the run goes on as without it, and does not ask in circles.
func TestAnApprovalThatNeverFits(t *testing.T) {
	g, s := stampRig(t, fine)
	id := g.ask(stages(t.TempDir())).ID
	g.turns(2)
	s.approve()
	s.picky = "the approval of run 1 does not cover this job of step plan: the command is not what approval 41 shows"
	g.turns(8)
	v := g.want(id, "running", "plan=review")
	g.under(1)
	if v.Stamp == nil || v.Stamp.State != stampOff || !strings.Contains(v.Stamp.Error, "the command is not what") || s.last().State != "ended" || len(s.list) != 1 {
		t.Fatalf("%+v, at the worker %+v", v.Stamp, s.last())
	}
}

func TestAWorkerThatGivesNone(t *testing.T) {
	g, s := stampRig(t, fine)
	s.off = "approvals of whole runs are off (gate.run_minutes)"
	id := g.ask(stages(t.TempDir())).ID
	g.turns(4)
	v := g.want(id, "running", "plan=review")
	g.under(1)
	if v.Stamp == nil || v.Stamp.State != stampOff || !strings.Contains(v.Stamp.Error, "gate.run_minutes") {
		t.Fatalf("the human is not told why: %+v", v.Stamp)
	}
	// Whatever the human does next is a reason to ask once more.
	s.off = ""
	g.ask(`{"op":"approve","id":1}`)
	g.turns(2)
	if g.want(id, "running", "dig/1/hole=ready"); len(s.plans) != 1 {
		t.Fatal("never asked again")
	}
	// A worker from before these approvals knows no such command.
	g, _ = stampRig(t, fine)
	g.f.stamps = nil
	id = g.ask(stages(t.TempDir())).ID
	g.turns(4)
	g.want(id, "running", "plan=review")
	g.under(1)
}

// A worker that does not answer holds a run for two minutes. Then its jobs go as without the setting, and say themselves what is wrong.
func TestAWorkerThatDoesNotAnswer(t *testing.T) {
	g, s := stampRig(t, fine)
	s.down = true
	id := g.ask(stages(t.TempDir())).ID
	later := func(n int) { // turns with the pause between two questions
		for range n {
			clear(g.e.polled)
			g.turns(1)
		}
	}
	later(stampTries - 1)
	var out strings.Builder
	show(&out, request{Op: "get"}, g.want(id, "running", "plan=ready"))
	if len(g.f.jobs) != 0 || !strings.Contains(out.String(), "could not be asked for yet: worker: the store is locked") {
		t.Fatalf("%d jobs, and the human reads\n%s", len(g.f.jobs), out.String())
	}
	later(4)
	v := g.want(id, "running", "plan=review")
	g.under(1)
	if v.Stamp == nil || v.Stamp.State != stampOff || !strings.Contains(v.Stamp.Error, "the store is locked") {
		t.Fatalf("the human is not told why: %+v", v.Stamp)
	}
	// It answers again, and what the human does next is a reason to ask.
	s.down = false
	g.ask(`{"op":"approve","id":1}`)
	later(3)
	if g.want(id, "running", "dig/1/hole=ready"); len(s.plans) != 1 || s.ends != 1 {
		t.Fatalf("%d requests, ended %d times", len(s.plans), s.ends)
	}
}

// A step the worker cannot run now is asked about again before it starts, and else goes its own way.
func TestAStepNobodyCouldShow(t *testing.T) {
	g, s := stampRig(t, fine)
	s.cover = map[string]string{"plan": "error"}
	id := g.ask(stages(t.TempDir())).ID
	g.turns(2)
	s.approve()
	g.turns(3)
	g.want(id, "running", "plan=review")
	g.under(1) // asked a moment ago, and still an error: the worker says itself why it refuses, or takes it
	_, _ = g.s.change(id, func(r *Run) error {
		r.Steps["plan"].again("once more")
		r.Stamp.Asked = "2020-01-01T00:00:00Z"
		return nil
	})
	s.cover = nil
	g.turns(3)
	g.want(id, "running", "plan=review")
	g.under(2, "41 --run 1 --step plan")
	if len(s.plans) != 2 {
		t.Fatalf("%d requests", len(s.plans))
	}
}

func TestAFailedRunKeepsItsApproval(t *testing.T) {
	bad := true
	g, s := stampRig(t, func(int, string, string) (string, string) {
		if bad {
			return "failed", "no luck"
		}
		return "done", "ok"
	})
	id := g.ask(`{"op":"create","start":true,"definition":{"name":"w","title":"W","steps":[{"id":"a","retries":1,"prompt":"p"}]}}`).ID
	g.turns(2)
	s.approve()
	g.turns(5)
	g.want(id, "failed", "a=failed")
	bad = false
	g.ask(`{"op":"retry","id":1}`)
	g.turns(4)
	g.want(id, "done")
	g.under(3, "41 --run 1 --step a", "41 --run 1 --step a", "41 --run 1 --step a")
	if len(s.plans) != 1 {
		t.Fatal("a retry asked again")
	}
}

// Stop, taking it back and removing the run end it in the same call; the engine does it when the worker was away.
func TestTheHumanEndsIt(t *testing.T) {
	start := func(t *testing.T) (*rig, *stamps) {
		g, s := stampRig(t, func(int, string, string) (string, string) { return "running", "" })
		g.serve()
		g.ask(stages(t.TempDir()))
		g.turns(2)
		s.approve()
		g.turns(2)
		g.want(1, "running", "plan=running")
		return g, s
	}
	t.Run("stop", func(t *testing.T) {
		g, s := start(t)
		if v := g.ask(`{"op":"stop","id":1}`); s.last().State != "ended" || v.Stamp != nil {
			t.Fatalf("after stop %+v", s.last())
		}
	})
	t.Run("revoke", func(t *testing.T) {
		g, s := start(t)
		t.Setenv("KOMBINAT_ACTOR", "module:other")
		if _, err := g.try(`{"op":"revoke","id":1}`); codeOf(err) != "forbidden" {
			t.Fatal(err)
		}
		t.Setenv("KOMBINAT_ACTOR", "")
		v := g.ask(`{"op":"revoke","id":1}`)
		if s.last().State != "ended" || v.Stamp != nil || v.Status != runPaused || v.is("plan") != stRunning {
			t.Fatalf("%+v, run %s", s.last(), v.Status)
		}
		g.f.jobs[0]["state"], g.f.jobs[0]["text"] = "done", "ok"
		g.turns(3)
		if g.want(1, "paused", "plan=review"); len(s.plans) != 1 {
			t.Fatal("asked again by itself")
		}
		if _, err := g.try(`{"op":"revoke","id":1}`); codeOf(err) != "conflict" {
			t.Fatal(err)
		}
	})
	t.Run("remove", func(t *testing.T) {
		g, s := start(t)
		_, _ = g.s.change(1, func(r *Run) error { r.halt(runFailed, "x"); r.Cancels = nil; return nil })
		if s.last().State != stampActive {
			t.Fatal("a failed run keeps it for a retry")
		}
		s.down = true
		if _, err := g.try(`{"op":"remove","id":1}`); codeOf(err) != "conflict" {
			t.Fatalf("removed, with its approval still alive: %v", err)
		}
		s.down = false
		if _, err := g.try(`{"op":"remove","id":1}`); err != nil || s.last().State != "ended" {
			t.Fatalf("%v, %+v", err, s.last())
		}
	})
	t.Run("the worker was away", func(t *testing.T) {
		g, s := start(t)
		s.down = true
		g.ask(`{"op":"stop","id":1}`)
		g.turns(1)
		if s.last().State == "ended" {
			t.Fatal("no answer, yet ended")
		}
		s.down = false
		g.restart()
		g.turns(1)
		if r, _ := g.s.read(1); s.last().State != "ended" || r.Unstamp != 0 {
			t.Fatalf("%+v, %d", s.last(), r.Unstamp)
		}
	})
	t.Run("the setting is turned off", func(t *testing.T) {
		g, s := start(t)
		g.setting(false)
		g.turns(2)
		if v := g.want(1, "running", "plan=running"); v.Stamp != nil || s.last().State != "ended" {
			t.Fatalf("%+v, %+v", v.Stamp, s.last())
		}
	})
}

// Turning the setting off also ends the approval that a failed run keeps for its retry.
func TestTurnedOffAfterAFailure(t *testing.T) {
	g, s := stampRig(t, func(int, string, string) (string, string) { return "failed", "no luck" })
	g.ask(`{"op":"create","start":true,"definition":{"name":"w","title":"W","steps":[{"id":"a","prompt":"p"}]}}`)
	g.turns(2)
	s.approve()
	g.turns(5)
	if g.want(1, "failed"); s.last().State != stampActive {
		t.Fatalf("a failed run keeps it: %+v", s.last())
	}
	g.setting(false)
	g.turns(2)
	if v := g.want(1, "failed"); v.Stamp != nil || s.last().State != "ended" {
		t.Fatalf("%+v, at the worker %+v", v.Stamp, s.last())
	}
}

// The answer to a question comes after the human stopped the run: what it brought is taken back.
func TestAnApprovalThatComesTooLate(t *testing.T) {
	g, s := stampRig(t, fine)
	id := g.ask(stages(t.TempDir())).ID
	inner := g.f.stamps
	g.f.stamps = func(args []string, stdin string) (int, string, string) {
		if args[0] == "ask" {
			g.f.stamps = inner
			g.serve()
			g.ask(`{"op":"stop","id":1}`)
			if r, _ := g.s.read(id); r.Unstamp == 0 {
				t.Error("nobody would take back what is just being asked for")
			}
		}
		return inner(args, stdin)
	}
	g.turns(3)
	if g.want(id, "stopped"); len(s.list) != 1 || s.last().State != "ended" {
		t.Fatalf("an approval was left behind: %+v", s.list)
	}
}

func TestTheCoordinatorGoesUnderItToo(t *testing.T) {
	g, s := stampRig(t, func(_ int, title, _ string) (string, string) { return "done", "For the human: fine" })
	id := g.ask(project(t.TempDir())).ID
	g.turns(3)
	if len(g.f.jobs) != 0 || len(s.plans) != 1 || quote(s.plans[0].Steps[3]) != quote(stampStep{ID: coordPath, Title: "Koordynator", Agent: "keeper"}) {
		t.Fatalf("%d jobs, plans %s", len(g.f.jobs), quote(s.plans))
	}
	s.approve()
	g.turns(6)
	g.want(id, "running", "walls=review")
	g.under(3, "41 --run 1 --step @coordinator", "41 --run 1 --step walls", "41 --run 1 --step @coordinator")
	if len(s.plans) != 1 {
		t.Fatal("asked twice")
	}
}

// The log names a run's approval, so the engine need not wait for its next look.
func TestFollowNamesApprovals(t *testing.T) {
	g := newRig(t, fine)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	calls := 0
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		list := []map[string]any{{"id": calls, "payload": map[string]any{"job": 3, "approval": 9}}, {"id": calls, "payload": map[string]any{"approval": 41}}}
		if calls > 2 {
			<-r.Context().Done()
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "data": list})
	})}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = srv.Serve(l) }()
	defer srv.Close()
	g.e.bus.client = &http.Client{Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "tcp", l.Addr().String())
	}}}
	names := make(chan int64, 8)
	go g.e.bus.follow(ctx, names)
	if a, b := <-names, <-names; a != 3 || b != -41 {
		t.Fatalf("named %d and %d", a, b)
	}
}
