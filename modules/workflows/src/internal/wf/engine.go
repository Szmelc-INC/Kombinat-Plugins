package wf

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

const coordPath = "@coordinator"

// engine moves runs on. A turn has three parts: under the lock it decides what
// to do and writes that down; without the lock it talks to other modules; under
// the lock again it notes what came of it. A job is written down before it is
// asked for, and found again by its token, so a crash never pays for it twice.
type engine struct {
	c      Config
	store  Store
	bus    *bus
	log    func(format string, a ...any)
	t      func(string, ...string) string
	polled map[string]time.Time // token → last look
	fresh  map[string]bool      // tokens written down in this turn
	quiet  map[int64]time.Time  // ended runs and drafts, by the time of their file
	off    map[int64]bool       // runs to which the worker gave no approval since this engine started
	events []event

	mu      sync.Mutex
	probing map[string]bool // checks of the world on their way, by token
	probed  []outcome       // their answers
}

const maxProbes = 4 // checks of the world on their way at once

func newEngine(c Config, s Store, b *bus, log func(string, ...any)) *engine {
	b.dispatcher = c.Modules.Dispatcher
	return &engine{c: c, store: s, bus: b, log: log, t: texts(c.Output.Locale), polled: map[string]time.Time{}, fresh: map[string]bool{}, quiet: map[int64]time.Time{}, off: map[int64]bool{}, probing: map[string]bool{}}
}

// ---- deciding ---------------------------------------------------------------------------

func (e *engine) news(r *Run, what, step, summary string) {
	e.events = append(e.events, newEvent(r, what, step, summary))
}

func (e *engine) waiting(r *Run, s *Step, p, what string) {
	ev := newEvent(r, "waiting", p, "Waits for the human: "+r.Title+", "+s.title())
	ev.Payload["what"], ev.level, ev.text = what, "attention", e.t("notify."+what, "{step}", s.title())
	e.events = append(e.events, ev)
}

// advance decides everything that can be decided without another module.
func (e *engine) advance(r *Run) {
	if r.Status != runRunning {
		return
	}
	done := e.block(r, r.Definition.Steps, "")
	if r.Status != runRunning || !done {
		return
	}
	r.Status, r.Finished = runDone, now()
	r.Output = strings.TrimSpace(r.render(r.Definition.Output, "", false, e.c.Limits.ValueMaxBytes))
	if r.Coord != nil {
		r.Coord.Queue = nil
	}
	r.unstamp()
	ev := newEvent(r, "done", "", "Workflow finished: "+r.Title)
	ev.level, ev.text = "done", e.t("notify.done")
	e.events = append(e.events, ev)
}

// block moves the steps of one block and reports whether all of them ended.
func (e *engine) block(r *Run, steps []Step, prefix string) bool {
	all := true
	for i := range steps {
		s := &steps[i]
		p := prefix + s.ID
		st := r.Steps[p]
		if st.final() {
			continue
		}
		if st == nil || st.Status == "" {
			ready := true
			for _, a := range after(steps, i) {
				ready = ready && r.Steps[prefix+a].final()
			}
			if !ready {
				all = false
				continue
			}
			if st == nil {
				st = &StepState{}
				r.Steps[p] = st
			}
			e.enter(r, s, st, prefix)
		}
		if st.Status == stRunning && len(s.Steps) > 0 {
			e.box(r, s, st, p)
		}
		if r.Status != runRunning {
			return false
		}
		all = all && st.final()
	}
	return all
}

// enter begins a step whose turn has come.
func (e *engine) enter(r *Run, s *Step, st *StepState, prefix string) {
	p := prefix + s.ID
	st.Started, st.Finished, st.Error, st.Value = now(), "", "", nil
	if !r.holds(s.When, prefix) {
		st.Status, st.Finished = stSkipped, now()
		return
	}
	switch s.kind() {
	case "agent":
		st.Round++
		st.Attempt, st.Note, st.Status = 0, "", stReady
		if s.Start == "manual" {
			st.Status = stStart
			e.waiting(r, s, p, "start")
		}
	case "gate":
		st.Status, st.Report, st.Note = stGate, r.render(s.Message, prefix, false, e.c.Limits.ValueMaxBytes), ""
		e.waiting(r, s, p, "gate")
	case "check":
		if s.Assert != nil {
			st.Round, st.Status, st.Probe = st.Round+1, stChecking, token(r.ID)
			return
		}
		ok := r.holds(s.Condition, prefix)
		st.Value = ok
		if ok || s.OnFail == "continue" {
			st.Status, st.Finished = stDone, now()
			return
		}
		e.failed(r, s, st, p, "the check does not hold")
	case "loop":
		st.Status, st.Round = stRunning, 1
	case "foreach":
		st.Items = r.items(s, prefix)
		if len(st.Items) > s.Max {
			st.Error = fmt.Sprintf("%d of %d items taken", s.Max, len(st.Items))
			st.Items = st.Items[:s.Max]
		}
		st.Status = stRunning
	}
}

// box moves a loop or a foreach.
func (e *engine) box(r *Run, s *Step, st *StepState, p string) {
	if s.kind() == "foreach" {
		room, ended := max(1, s.Parallel), 0
		for k := 0; k < len(st.Items) && room > 0 && r.Status == runRunning; k++ {
			if e.block(r, s.Steps, p+"/"+strconv.Itoa(k+1)+"/") {
				ended++
			} else {
				room--
			}
		}
		if ended == len(st.Items) && r.Status == runRunning {
			st.Status, st.Finished = stDone, now()
		}
		return
	}
	for r.Status == runRunning {
		prefix := p + "/" + strconv.Itoa(st.Round) + "/"
		if !e.block(r, s.Steps, prefix) {
			return
		}
		switch {
		case s.Until != nil && r.holds(s.Until, prefix), s.Until == nil && st.Round >= s.Max:
			st.Status, st.Value, st.Finished = stDone, true, now()
			return
		case st.Round >= s.Max && s.OnExhausted == "continue":
			st.Status, st.Value, st.Finished = stDone, false, now()
			st.Error = fmt.Sprintf("not reached in %d rounds", s.Max)
			return
		case st.Round >= s.Max:
			e.failed(r, s, st, p, fmt.Sprintf("not reached in %d rounds", s.Max))
			return
		}
		st.Round++
	}
}

// failed ends a step that cannot go on: the run stops, the run goes on without
// it, or the human decides about this step while the others go on.
func (e *engine) failed(r *Run, s *Step, st *StepState, p, why string) {
	st.Error, st.Finished = line(why, 1000), now()
	st.Job = nil
	switch s.onFail() {
	case "continue":
		st.Status = stSkipped
		e.news(r, "step", p, "Went on without: "+s.title())
	case "wait":
		st.Status = stFailed
		e.waiting(r, s, p, "failed")
	default:
		st.Status = stFailed
		e.end(r, s.title()+": "+st.Error)
	}
}

func (e *engine) end(r *Run, why string) {
	r.halt(runFailed, why)
	ev := newEvent(r, "failed", "", "Workflow failed: "+r.Title)
	ev.level, ev.text = "error", r.Error // for the notice only: the log gets no words of agents
	e.events = append(e.events, ev)
}

// halt ends a run and takes back its open jobs. A failed one keeps the approval
// the human gave it, for their retry; anything else gives it up.
func (r *Run) halt(status, why string) {
	r.Status, r.Error, r.Finished = status, why, now()
	if status != runFailed || r.Stamp == nil || r.Stamp.State != stampActive {
		r.unstamp()
	}
	drop := func(st *StepState) {
		if st.Job != nil {
			r.Cancels = append(r.Cancels, st.Job)
			st.Job, st.Status = nil, stCancelled
		} else if st.Status == stReady || st.Status == stChecking {
			st.Status = stCancelled
		}
	}
	for _, st := range r.Steps {
		drop(st)
	}
	if r.Coord != nil {
		drop(&r.Coord.Turn)
		r.Coord.Turn = StepState{}
		r.Coord.Queue, r.Coord.Told = append(r.Coord.Told, r.Coord.Queue...), nil
		r.Coord.Held = true
	}
}

// ---- checks of the world ---------------------------------------------------------------------

// probe is one question for the assertions module. Asking twice does no harm,
// so after a crash a step that still checks simply asks again.
type probe struct {
	run         int64
	step, token string
	body, why   string // the request, or why there is none
}

// probes names the checks whose turn has come. They run beside the turns, so a
// slow one holds nothing but its own step.
func (e *engine) probes(r *Run) []probe {
	var out []probe
	if r.Status != runRunning {
		return nil
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	for _, p := range r.paths() {
		st, s := r.Steps[p], r.Definition.find(p)
		if st.Status != stChecking || e.probing[st.Probe] || len(e.probing) >= maxProbes || s == nil || s.Assert == nil {
			continue
		}
		e.probing[st.Probe] = true
		body, err := r.question(s.Assert, strings.TrimSuffix(p, s.ID))
		x := probe{run: r.ID, step: p, token: st.Probe, body: body}
		if err != nil {
			x.why = err.Error()
		}
		out = append(out, x)
	}
	return out
}

// question builds the request. A value that turns out empty must not leave a weaker question behind.
func (r *Run) question(a *Assert, prefix string) (string, error) {
	q := map[string]any{"op": "check", "dir": r.Dir}
	if a.Name != "" {
		q["name"] = a.Name
	} else {
		own := *a
		for key, text := range map[string]*string{"path": &own.Path, "since": &own.Since} {
			if *text == "" {
				continue
			}
			if *text = strings.TrimSpace(r.render(*text, prefix, false, 1000)); *text == "" {
				return "", fail("invalid", "%s is empty: the step it names gave no such value", key)
			}
		}
		q["assert"] = own
	}
	raw, err := json.Marshal(q)
	return string(raw), err
}

func (e *engine) probe(ctx context.Context, x probe) {
	v := verdict{Verdict: "unknown", Evidence: x.why}
	if x.why == "" {
		v = e.bus.assert(ctx, e.c.Modules.Assertions, x.body)
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if ctx.Err() != nil {
		delete(e.probing, x.token) // the engine stops: the next one asks again
		return
	}
	e.probed = append(e.probed, outcome{run: x.run, step: x.step, token: x.token, verdict: &v})
}

// answers takes the verdicts that have come.
func (e *engine) answers() (got []outcome) {
	e.mu.Lock()
	defer e.mu.Unlock()
	got, e.probed = e.probed, nil
	for _, o := range got {
		delete(e.probing, o.token)
	}
	return got
}

// await waits for the next verdict; false when none is on its way.
func (e *engine) await(ctx context.Context) bool {
	for ctx.Err() == nil {
		e.mu.Lock()
		come, more := len(e.probed) > 0, len(e.probing) > 0
		e.mu.Unlock()
		if come || !more {
			return come
		}
		time.Sleep(20 * time.Millisecond)
	}
	return false
}

// checked notes a verdict. Only true lets the step pass.
func (e *engine) checked(r *Run, o *outcome) bool {
	st, s := r.Steps[o.step], r.Definition.find(o.step)
	if st == nil || s == nil || st.Status != stChecking || st.Probe != o.token {
		return false // stopped or done again meanwhile
	}
	v := o.verdict
	st.Probe, st.Report = "", v.Verdict+": "+v.Evidence
	st.Value = map[string]any{"verdict": v.Verdict, "evidence": v.Evidence, "head": v.Head}
	if v.Verdict == "true" || s.OnFail == "continue" {
		st.Status, st.Finished = stDone, now()
		return true
	}
	why := "the assertion is false: "
	if v.Verdict != "false" {
		why = "the assertion cannot be decided, which counts as not held: "
	}
	e.failed(r, s, st, o.step, why+v.Evidence)
	return true
}

// ---- jobs ------------------------------------------------------------------------------------

// send is one job to ask for.
type send struct {
	run    int64
	step   string
	job    Job
	args   []string
	prompt string
	again  bool // asked before, answer unknown: look for it first
}

func (r *Run) agent(c Config, own string, full bool) string {
	for _, a := range []Agents{r.Agents, r.Definition.Agents, c.Agents} {
		if own == "" {
			own = a.Text
			if full {
				own = a.Full
			}
		}
	}
	return own
}

// module answers who gets the job of a step.
func (e *engine) module(r *Run, s *Step) string {
	if r.agent(e.c, s.Agent, s.Needs == "full") == "auto" {
		return e.c.Modules.Dispatcher
	}
	return e.c.Modules.Worker
}

// lost ends a round that could not go on with its conversation. It never starts
// a new one by itself: the human hears why, and their retry does.
func (e *engine) lost(r *Run, s *Step, st *StepState, p, why string) {
	st.Talk = nil
	own := *s
	own.OnFail = "wait"
	e.failed(r, &own, st, p, line(why, 700)+". Trying again starts a new conversation with the last report and the remarks.")
}

// order builds the request for one job: the dispatcher picks an "auto" agent,
// the worker gets a named one.
func (e *engine) order(r *Run, s *Step, job *Job, title string) []string {
	full := s.Needs == "full"
	agent := r.agent(e.c, s.Agent, full)
	job.Module = e.module(r, s)
	args := []string{"--json", "enqueue", agent, "--stdin", "--title", line(job.Token+" "+title, 180)}
	if s.Model != "" {
		args = append(args, "--model", s.Model)
	}
	if s.Effort != "" {
		args = append(args, "--effort", s.Effort)
	}
	if agent == "auto" {
		role, needs, hard := s.Role, s.Needs, s.Complexity
		if role == "" {
			role = map[bool]string{true: "code", false: "write"}[full]
		}
		if needs == "" {
			needs = "none"
		}
		if hard == 0 {
			hard = 3
		}
		args = append(args, "--role", role, "--needs", needs, "--complexity", strconv.Itoa(hard))
	}
	if full {
		args = append(args, "--dir", r.Dir)
	}
	if s.Tools != "" {
		args = append(args, "--tools", s.Tools)
	}
	if job.From != 0 {
		args = append(args, "--continue", strconv.FormatInt(job.From, 10))
	} else if s.Keep {
		args = append(args, "--keep-session")
	}
	if job.Stamp != 0 {
		args = append(args, "--run-stamp", strconv.FormatInt(job.Stamp, 10), "--run", strconv.FormatInt(r.ID, 10), "--step", s.ID)
	}
	return args
}

// sends writes down the jobs whose turn has come.
func (e *engine) sends(r *Run) []send {
	var out []send
	open := 0
	each := func(fn func(p string, st *StepState)) {
		for _, p := range r.paths() {
			fn(p, r.Steps[p])
		}
	}
	again := func(p string, st *StepState, s *Step, title string, prompt func() (string, error)) {
		text, err := prompt()
		if err != nil {
			text = "" // it was built once, so only a changed config gets here; the lookup still works
		}
		out = append(out, send{r.ID, p, *st.Job, e.order(r, s, st.Job, title), text, true})
	}
	each(func(p string, st *StepState) {
		if st.Job != nil {
			open++
			if s := r.Definition.find(p); st.Status == stSending && !e.fresh[st.Job.Token] && s != nil && due(st) {
				again(p, st, s, r.Title+": "+s.title(), func() (string, error) { return r.prompt(e.c, s, p) })
			}
		}
	})
	if r.Coord != nil {
		turn, s := &r.Coord.Turn, r.coordStep()
		title := r.Title + ": coordinator"
		build := func() (string, error) { return r.coordPrompt(e.c) }
		switch {
		case turn.Job != nil && turn.Status == stSending && !e.fresh[turn.Job.Token]:
			if !due(turn) {
				break
			}
			again(coordPath, turn, s, title, build)
		case turn.Job == nil && r.Status == runRunning && len(r.Coord.Queue) > 0 && !r.Coord.Held && due(turn) && e.allowed(r):
			stamp, hold := e.under(r, s)
			if hold {
				break
			}
			r.Coord.Told, r.Coord.Queue = r.Coord.Queue, nil
			prompt, err := build()
			if err != nil {
				turn.Error, r.Coord.Held = err.Error(), true
				break
			}
			out = append(out, e.begin(r, turn, s, coordPath, title, prompt, stamp))
		}
	}
	each(func(p string, st *StepState) {
		if st.Status != stReady || r.Status != runRunning || open >= e.c.Limits.Parallel || !due(st) {
			return
		}
		// The next stage reads what the coordinator wrote about the last one; a
		// repeat the human asked for does not wait.
		if r.Coord.busy() && st.fresh() {
			return
		}
		if !e.allowed(r) {
			return
		}
		s := r.Definition.find(p)
		stamp, hold := e.under(r, s)
		if hold {
			return
		}
		prompt, err := r.prompt(e.c, s, p)
		if err != nil {
			e.failed(r, s, st, p, err.Error())
			return
		}
		if st.Talk != nil && st.Talk.Module != e.module(r, s) {
			e.lost(r, s, st, p, "its conversation belongs to "+st.Talk.Module+", and the settings now send this step elsewhere")
			return
		}
		open++
		out = append(out, e.begin(r, st, s, p, r.Title+": "+s.title(), prompt, stamp))
	})
	return out
}

func soon(seconds int) string {
	return time.Now().Add(time.Duration(seconds) * time.Second).UTC().Format(time.RFC3339)
}

func due(st *StepState) bool {
	at, err := time.Parse(time.RFC3339, st.NotUntil)
	return err != nil || !time.Now().Before(at)
}

func (e *engine) begin(r *Run, st *StepState, s *Step, p, title, prompt string, stamp int64) send {
	st.Job = &Job{Token: token(r.ID), State: "asked", Stamp: stamp}
	if st.Talk != nil {
		st.Job.From = st.Talk.ID
	}
	st.told(st.Job.Token)
	st.Status = stSending
	r.Jobs++
	e.fresh[st.Job.Token] = true
	args := e.order(r, s, st.Job, title)
	return send{r.ID, p, *st.Job, args, prompt, false}
}

// allowed holds a run that used up its jobs until the human allows more.
func (e *engine) allowed(r *Run) bool {
	if r.Jobs < r.Budget {
		return true
	}
	r.Status = runPaused
	r.Error = fmt.Sprintf("%d agent jobs are used up; resume allows %d more", r.Jobs, r.Definition.jobs(e.c))
	ev := newEvent(r, "paused", "", "Workflow paused: "+r.Title)
	ev.Payload["error"], ev.level, ev.text = r.Error, "attention", e.t("notify.budget")
	e.events = append(e.events, ev)
	return false
}

// coordStep is the coordinator seen as a step: a text agent.
func (r *Run) coordStep() *Step {
	co := r.Definition.Project.Coordinator
	return &Step{ID: coordPath, Agent: co.Agent, Model: co.Model, Effort: co.Effort, Role: "summarize"}
}

// state finds the step or the coordinator's turn that a job belongs to.
func (r *Run) state(p, token string) *StepState {
	st := r.Steps[p]
	if p == coordPath && r.Coord != nil {
		st = &r.Coord.Turn
	}
	if st == nil || st.Job == nil || st.Job.Token != token {
		return nil
	}
	return st
}

// ---- one turn ----------------------------------------------------------------------------------

type outcome struct {
	send   *send  // set for an answer to a send
	run    int64  // else for a look at a job
	step   string //
	token  string
	job    jobView
	answer string
	err    error
	refuse bool // the module said no; asking again changes nothing

	verdict *verdict // set for the answer to a check of the world
}

type taken struct {
	run int64
	job Job
}

type papers struct {
	run         int64
	dir, folder string
	files       map[string]string
	sum         string
}

// turn does one round for every run; hot = jobs that an event named, nil = look at all.
func (e *engine) turn(ctx context.Context, hot map[int64]bool) (bool, error) {
	var asks []send
	var looks []outcome
	var drops []taken
	var paper []papers
	var checks []probe
	var stamps []stampCall
	err := e.each(func(r *Run) {
		e.advance(r)
		checks = append(checks, e.probes(r)...)
		s := e.sends(r)
		asks = append(asks, s...)
		if q, ok := e.settle(r, hot); ok {
			stamps = append(stamps, q)
		}
		look := func(p string, st *StepState) {
			j := st.Job
			if j == nil || j.ID == 0 {
				return
			}
			if hot == nil || hot[j.ID] || hot[j.Worker] || time.Since(e.polled[j.Token]) >= time.Duration(e.c.Engine.RecheckSeconds)*time.Second {
				looks = append(looks, outcome{run: r.ID, step: p, token: j.Token, job: jobView{ID: j.ID, Module: j.Module}})
			}
		}
		for p, st := range r.Steps {
			look(p, st)
		}
		if r.Coord != nil {
			look(coordPath, &r.Coord.Turn)
		}
		for _, j := range r.Cancels {
			if time.Since(e.polled["cancel "+j.Token]) >= 20*time.Second {
				e.polled["cancel "+j.Token] = time.Now()
				drops = append(drops, taken{r.ID, *j})
			}
		}
		if files, sum := r.papers(); sum != r.PapersSum {
			paper = append(paper, papers{r.ID, r.PapersRoot, r.Papers, files, sum})
		}
	})
	for _, x := range checks {
		go e.probe(ctx, x)
	}
	if err != nil {
		return false, err
	}
	e.flush(ctx)

	wrote := map[int64]error{}
	for _, p := range paper {
		wrote[p.run] = writePapers(p.dir, p.folder, p.files)
	}
	got := e.answers()
	for i := range asks {
		if ctx.Err() != nil {
			break
		}
		a := &asks[i]
		if err := wrote[a.run]; err != nil {
			got = append(got, outcome{send: a, err: fmt.Errorf("the project's papers cannot be written: %w", err)})
			continue
		}
		got = append(got, e.ask(ctx, a))
	}
	for _, l := range looks {
		if ctx.Err() != nil {
			break
		}
		e.polled[l.token] = time.Now()
		l.job, l.answer, l.err = e.bus.look(ctx, e.c, l.job)
		if l.err == nil || codeOf(l.err) == "not_found" {
			got = append(got, l)
		} else {
			e.log("run %d, %s: %v", l.run, l.step, l.err)
		}
	}
	var said []stampSaid
	for _, q := range stamps {
		if ctx.Err() != nil {
			break
		}
		e.polled[q.key()] = time.Now()
		said = append(said, e.bus.stamp(ctx, e.c.Modules.Worker, q))
	}
	var gone []string
	for _, d := range drops {
		if e.bus.cancel(ctx, d.job) {
			gone = append(gone, d.job.Token)
		}
	}
	if len(got)+len(gone)+len(paper)+len(said) == 0 {
		return false, nil
	}
	err = e.each(func(r *Run) {
		touched := false
		for _, p := range paper {
			if p.run != r.ID {
				continue
			}
			touched = true
			if r.PapersErr = ""; wrote[r.ID] != nil {
				r.PapersErr = line(wrote[r.ID].Error(), 300)
				e.log("run %d: papers: %v", r.ID, wrote[r.ID])
			} else {
				r.PapersSum = p.sum
			}
		}
		for i := range got {
			if o := &got[i]; o.send != nil && o.send.run == r.ID {
				e.sent(r, o)
				touched = true
			} else if o.verdict != nil && o.run == r.ID {
				touched = e.checked(r, o) || touched
			} else if o.send == nil && o.run == r.ID {
				touched = e.looked(r, o) || touched
			}
		}
		for i := range said {
			if said[i].call.run == r.ID {
				e.stamped(r, &said[i])
				touched = true
			}
		}
		for i := len(r.Cancels) - 1; i >= 0; i-- {
			for _, tok := range gone {
				if r.Cancels[i].Token == tok {
					r.Cancels = append(r.Cancels[:i], r.Cancels[i+1:]...)
					touched = true
					break
				}
			}
		}
		if touched {
			e.advance(r)
		}
	})
	e.flush(ctx)
	return true, err
}

// each runs fn over every run that may need the engine, under the lock, and
// saves those it changed.
func (e *engine) each(fn func(*Run)) error {
	unlock, err := e.store.lock("lock", true)
	if err != nil {
		return err
	}
	defer unlock()
	ids, err := e.store.ids()
	if err != nil {
		return err
	}
	for _, id := range ids {
		info, err := os.Stat(e.store.runFile(id))
		if err != nil || e.quiet[id].Equal(info.ModTime()) {
			continue // nothing to do since the last look
		}
		r, err := e.store.read(id)
		if err != nil {
			e.log("%v", err)
			continue
		}
		idle := func() bool {
			return r.ended() && len(r.Cancels) == 0 && r.Unstamp == 0 && (e.c.Gates.RunStamp || !r.Stamp.live()) // turned off: settle gives it up
		}
		if r.Status == runDraft || (idle() && r.Papers == "") {
			e.hush(id, info.ModTime())
			continue
		}
		was := digest(r)
		fn(r)
		if digest(r) != was {
			if err := e.store.save(r); err != nil {
				return err
			}
		} else if idle() {
			e.hush(id, info.ModTime())
		}
	}
	return nil
}

// hush leaves a run alone until its file changes. A file written just now may
// change again within the same clock tick, so that one is read once more.
func (e *engine) hush(id int64, written time.Time) {
	if time.Since(written) > 2*time.Second {
		e.quiet[id] = written
	}
}

func digest(r *Run) string {
	raw, _ := json.Marshal(r)
	return string(raw)
}

func (e *engine) ask(ctx context.Context, a *send) outcome {
	o := outcome{send: a}
	if a.again {
		job, found, err := e.bus.find(ctx, a.job)
		if err != nil {
			o.err = fmt.Errorf("%w: %w", errUnknown, err)
			return o
		}
		if found {
			o.job = job
			return o
		}
	}
	o.job, o.refuse, o.err = e.bus.enqueue(ctx, a.job.Module, a.args, a.prompt)
	return o
}

// sent notes what came of asking for a job.
func (e *engine) sent(r *Run, o *outcome) {
	tok := o.send.job.Token
	delete(e.fresh, tok)
	unknown := o.err != nil && isUnknown(o.err)
	st := r.state(o.send.step, tok)
	if st == nil {
		// The human stopped the run meanwhile: the job is on the list to take back.
		for i, j := range r.Cancels {
			if j.Token != tok || unknown {
				continue
			}
			if o.err != nil {
				r.Cancels = append(r.Cancels[:i], r.Cancels[i+1:]...)
				return
			}
			j.ID = o.job.ID
			delete(e.polled, "cancel "+tok)
			return
		}
		return
	}
	s, coord := r.Definition.find(o.send.step), o.send.step == coordPath
	if o.err != nil && !unknown {
		st.untold()
	}
	switch {
	case o.err == nil:
		st.Error, st.NotUntil = "", ""
		st.Job.ID, st.Status = o.job.ID, stRunning
		st.Job.take(o.job)
		e.news(r, "job", o.send.step, fmt.Sprintf("Agent job %d for %s", o.job.ID, r.Title))
	case unknown:
		st.Error = line(o.err.Error(), 500) // stays "sending": the next turn looks for it
		if o.send.again {
			st.NotUntil = soon(15)
		}
		e.log("run %d, %s: %v", r.ID, o.send.step, o.err)
	case codeOf(o.err) == "uncovered":
		// Nothing was queued. What became of the approval decides how it goes on.
		e.doubt(r, st.Job.Stamp, o.err.Error())
		r.back(st, coord)
	case o.refuse:
		r.Jobs--
		if coord {
			r.coordFailed(o.err.Error())
			return
		}
		// Refused for another reason (a stamp's gate, a set, an agent), the conversation is still there.
		if st.Job.From != 0 && strings.Contains(o.err.Error(), "--continue") {
			e.lost(r, s, st, o.send.step, o.err.Error())
			return
		}
		e.failed(r, s, st, o.send.step, o.err.Error())
	default:
		r.back(st, coord)
		st.Error, st.NotUntil = line(o.err.Error(), 500), soon(30)
		e.log("run %d, %s: %v", r.ID, o.send.step, o.err)
	}
}

func (r *Run) coordFailed(why string) {
	c := r.Coord
	c.Turn = StepState{Status: stFailed, Error: line(why, 500), Finished: now()}
	c.Queue, c.Told, c.Held = append(c.Told, c.Queue...), nil, true
}

func (j *Job) take(v jobView) {
	j.State, j.Approval, j.Why = v.State, v.Approval, line(v.Error, 300)
	if v.Agent != "" {
		j.Agent = v.Agent
	}
	if v.Job != 0 {
		j.Worker = v.Job
	}
}

// looked notes the state of a job and, once it ended, what it means.
func (e *engine) looked(r *Run, o *outcome) bool {
	st := r.state(o.step, o.token)
	if st == nil {
		return false
	}
	if o.err == nil && o.job.State == "cancelled" && o.job.Unstamp && st.Job.Stamp != 0 {
		// It never ran: the approval of the run ended first.
		e.doubt(r, st.Job.Stamp, o.job.Error)
		st.carry(e.c, o.job.Messages, false) // none was read: it never ran
		st.untold()
		r.back(st, o.step == coordPath)
		return true
	}
	why := ""
	switch {
	case o.err != nil:
		why = "the job is gone from " + o.job.Module
	case o.job.State == "done":
	case o.job.State == "failed":
		why = "the agent failed: " + o.job.Error
	case o.job.State == "cancelled":
		why = "the job was cancelled or its stamp refused: " + o.job.Error
	default:
		st.Job.take(o.job)
		return true
	}
	st.Job.take(o.job)
	if o.step == coordPath {
		if why != "" {
			r.coordFailed(why)
			return true
		}
		r.Coord.takeNotes(o.answer)
		r.Coord.Told = nil
		r.Coord.Turn = StepState{Status: stDone, Finished: now()}
		return true
	}
	s := r.Definition.find(o.step)
	if o.err == nil {
		r.note(o.step, st, o.job)
	}
	if o.err == nil && o.job.State == "failed" && o.job.Limit && st.Limited < e.c.Limits.UsageTries {
		st.carry(e.c, o.job.Messages, st.Job.From != 0)
		e.limited(r, s, st, o)
		return true
	}
	if why != "" && st.Job.From != 0 && o.job.State != "cancelled" {
		st.carry(e.c, o.job.Messages, false)
		e.lost(r, s, st, o.step, why)
		return true
	}
	if why == "" && s.Keep {
		st.Talk = &Talk{st.Job.Module, st.Job.ID}
	}
	var v any
	if why == "" {
		var err error
		if v, err = readAnswer(s.Output, o.answer, e.c.Limits.ValueMaxBytes); err != nil {
			why = err.Error()
			st.Report = cut(o.answer, e.c.Limits.ValueMaxBytes)
		}
	}
	if why != "" {
		st.carry(e.c, o.job.Messages, st.Talk != nil)
		// A refused stamp is the human's no: it is never tried again by itself.
		if o.job.State != "cancelled" && st.Attempt < s.Retries {
			st.Attempt++
			st.Job, st.Status, st.Error = nil, stReady, line(why, 1000)
			return true
		}
		if o.job.State == "cancelled" && s.onFail() == "continue" {
			own := *s
			own.OnFail = "wait"
			s = &own
		}
		e.failed(r, s, st, o.step, why)
		return true
	}
	st.Value, st.Report = v, cut(strings.TrimSpace(o.answer), e.c.Limits.ValueMaxBytes)
	st.Job.State = "done"
	st.Error, st.Remarks, st.Whole, st.Limited, st.Finished = "", "", false, 0, now()
	st.Unread = unread(o.job.Messages)
	last := *st.Job
	st.Job = nil
	if last.Agent != "" {
		st.By = last.Agent
	}
	st.Status = stDone
	if s.Review {
		st.Status = stReview
		e.waiting(r, s, o.step, "review")
		r.tell(o.step, "The stage \""+s.title()+"\" ended and waits for the human to accept it.")
	} else {
		e.news(r, "step", o.step, "Step done: "+r.Title+", "+s.title())
		if r.Definition.Project != nil {
			r.tell(o.step, "The stage \""+s.title()+"\" ended; nobody reviews it.")
		}
	}
	return true
}

// usageWait is the wait after a usage limit that names no time to come.
const usageWait = 30 * time.Minute

// limited puts a step that a usage limit stopped back in its place: that is no
// fault of the work, so it starts again by itself once the limit resets, under
// the same approval of the run, or asks for its own stamp like any job.
func (e *engine) limited(r *Run, s *Step, st *StepState, o *outcome) {
	at, err := time.Parse(time.RFC3339, o.job.Until)
	if err != nil || time.Until(at) < -15*time.Minute {
		at = time.Now().Add(usageWait)
	}
	at = at.Add(time.Minute) // the reset is given to the minute
	if st.Job.From != 0 {
		st.Talk = &Talk{st.Job.Module, st.Job.ID} // the stopped job is the latest turn of it
	}
	st.Job, st.Status = nil, stReady
	st.Limited++
	st.NotUntil = at.UTC().Format(time.RFC3339)
	st.Error = line(e.t("limited", "{time}", at.Local().Format("2006-01-02 15:04"), "{why}", o.job.Error), 1000)
	ev := newEvent(r, "limited", o.step, "Waits for a usage limit: "+r.Title+", "+s.title())
	ev.Payload["until"] = st.NotUntil
	e.events = append(e.events, ev)
}

// flush records the events and tells the human, outside of the lock.
func (e *engine) flush(ctx context.Context) {
	for _, ev := range e.events {
		if err := e.bus.emit(ctx, ev); err != nil {
			e.log("event %s: %v", ev.Action, err)
		}
		if ev.level != "" && e.c.Modules.Notifications != "" {
			if err := e.bus.notify(ctx, e.c.Modules.Notifications, ev); err != nil {
				e.log("notification: %v", err)
			}
		}
	}
	e.events = nil
}

// Engine is the worker entrypoint: turns until the core stops it.
func Engine(out, errOut io.Writer) int {
	c, err := loadConfig()
	var s Store
	if err == nil {
		s, err = openStore()
	}
	b := newBus()
	if err == nil && b.client == nil {
		err = fail("config", "no module bus: grant workflows:modules.call in config/core.local.toml")
	}
	if err != nil {
		fmt.Fprintln(errOut, "workflows:", err)
		return exitCodes[codeOf(err)]
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()
	said := map[string]time.Time{}
	e := newEngine(c, s, b, func(format string, a ...any) {
		// The same trouble is written once in ten minutes, not every second.
		text := fmt.Sprintf(format, a...)
		if time.Since(said[text]) > 10*time.Minute {
			said[text] = time.Now()
			fmt.Fprintln(out, now(), text)
		}
	})
	core := os.Getppid()
	names := make(chan int64, 256)
	go b.follow(ctx, names)
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	for ctx.Err() == nil {
		if os.Getppid() != core { // a killed core stops no one: never live on beside the next engine
			fmt.Fprintln(errOut, "workflows: the core is gone")
			return exitCodes["internal"]
		}
		s.beat()
		unlock, err := s.lock("engine.lock", false)
		if err == nil && unlock != nil {
			hot := map[int64]bool{}
			for more := true; more; {
				select {
				case id := <-names:
					hot[id] = true
				default:
					more = false
				}
			}
			if _, err := e.turn(ctx, hot); err != nil && ctx.Err() == nil {
				e.log("%v", err)
			}
			unlock()
		} else if err != nil {
			e.log("%v", err)
		}
		select {
		case <-ctx.Done():
		case <-tick.C:
		}
	}
	return 0
}

// tickOnce is the engine by hand: turns until nothing moves, a few at most.
func tickOnce(c Config, s Store) error {
	unlock, err := s.lock("engine.lock", false)
	if err != nil {
		return err
	}
	if unlock == nil {
		return fail("conflict", "the engine is running already")
	}
	defer unlock()
	b := newBus()
	if b.client == nil {
		return fail("config", "no module bus: run through kombinat with the modules.call grant (config/core.local.toml)")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
	defer cancel()
	var said []string
	e := newEngine(c, s, b, func(format string, a ...any) { said = append(said, fmt.Sprintf(format, a...)) })
	for range 4 {
		moved, terr := e.turn(ctx, nil)
		if err = terr; err != nil || (!e.await(ctx) && !moved) {
			break
		}
	}
	for _, l := range said {
		fmt.Fprintln(os.Stderr, l)
	}
	return err
}
