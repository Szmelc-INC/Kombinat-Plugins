package as

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"regexp"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"
)

// engine is the worker entrypoint. It alone talks to the model and carries out actions: a single
// run lasts 30 seconds at most, and a run that Discord or the voice asked for has too few nested
// calls left to reach an agent.
type engine struct {
	cfg   Config
	store Store
	bus   *bus
	log   func(format string, a ...any)

	lives *lives

	mu   sync.Mutex
	busy map[string]bool // ids of turns and actions in work
	wg   sync.WaitGroup
}

const parallel = 4

var limitRe = regexp.MustCompile(`(?i)rate.?limit|usage.?limit|quota|too many requests|\b429\b|limit reached|out of (?:extra usage|usage credits)|(?:hit|reached) your (?:[\w-]+ ){0,3}limit`)

// Engine runs until the core stops it.
func Engine(out, errOut io.Writer) int {
	c, err := loadConfig()
	var s Store
	if err == nil {
		s, err = openStore()
	}
	b := newBus()
	if err == nil && b == nil {
		err = fail("config", "no module bus: grant assistant:* in config/core.local.toml")
	}
	if err != nil {
		fmt.Fprintln(errOut, "assistant:", err)
		return exitCodes[codeOf(err)]
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()
	e := &engine{cfg: c, store: s, bus: b, busy: map[string]bool{}, log: func(format string, a ...any) { fmt.Fprintln(out, now(), fmt.Sprintf(format, a...)) }}
	core := os.Getppid()
	var swept time.Time
	for ctx.Err() == nil { // another engine may still be on its way out
		unlock, err := s.lock("engine.lock", false)
		if err == nil && unlock != nil {
			defer unlock()
			break
		}
		if os.Getppid() != core {
			return exitCodes["internal"]
		}
		pause(ctx, time.Second)
	}
	e.lives = newLives(s, time.Duration(c.Agent.Idle)*time.Second, e.log)
	defer e.lives.stop()
	e.recover()
	var woken, looked time.Time
	for ctx.Err() == nil {
		if os.Getppid() != core { // a killed core stops no one: never live on beside the next engine
			fmt.Fprintln(errOut, "assistant: the core is gone")
			return exitCodes["internal"]
		}
		if st, err := os.Stat(s.path("alive")); err != nil || time.Since(st.ModTime()) > time.Second {
			s.beat()
		}
		st, err := os.Stat(s.path("wake"))
		if (err == nil && !st.ModTime().Equal(woken)) || time.Since(looked) > 15*time.Second {
			if err == nil {
				woken = st.ModTime()
			}
			looked = time.Now()
			if err := e.look(ctx); err != nil {
				e.log("%v", err)
			}
		}
		if time.Since(swept) > time.Second {
			swept = time.Now()
			e.lives.sweep(nil)
		}
		pause(ctx, 50*time.Millisecond)
	}
	_ = os.Remove(s.path("alive"))
	e.lives.stop()
	e.wg.Wait()
	return 0
}

func pause(ctx context.Context, d time.Duration) {
	select {
	case <-ctx.Done():
	case <-time.After(d):
	}
}

// recover closes what the last engine left in the middle. A confirmed action is never begun late
// and never begun twice; a turn whose job may exist is looked for before anything else.
func (e *engine) recover() {
	unlock, err := e.store.lock("lock", true)
	if err != nil {
		return
	}
	defer unlock()
	all, _ := e.store.all()
	for _, t := range all {
		changed := false
		for _, x := range t.Turns {
			for _, a := range x.Actions {
				switch a.State {
				case actConfirmed:
					a.State, a.Result, changed = actFailed, tr(x.Locale, "result.notbegun"), true
				case actRunning:
					a.State, a.Result, changed = actFailed, tr(x.Locale, "result.unknown"), true
				}
			}
		}
		if changed {
			_ = e.store.save(t)
		}
	}
	_ = e.store.prune(e.cfg)
}

// look starts whatever waits: confirmed actions first, then new turns.
func (e *engine) look(ctx context.Context) error {
	all, err := e.store.all()
	if err != nil {
		return err
	}
	e.lives.sweep(func(k string) bool { _, err := os.Stat(e.store.path("talks", k+".json")); return err == nil })
	for _, t := range all {
		for _, x := range t.Turns {
			for _, a := range x.Actions {
				if a.State == actConfirmed {
					e.start(a.ID, true, func() { e.act(ctx, t.Name, a.ID) })
				}
			}
			if x.State == turnPending {
				e.start(x.ID, false, func() { e.turn(ctx, t.Name, x.ID) })
			}
		}
	}
	return nil
}

func (e *engine) start(id string, first bool, fn func()) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.busy[id] || (!first && len(e.busy) >= parallel) {
		return // a later look finds it again
	}
	e.busy[id] = true
	e.wg.Add(1)
	go func() {
		defer e.wg.Done()
		fn()
		e.mu.Lock()
		delete(e.busy, id)
		full := len(e.busy) == parallel-1
		e.mu.Unlock()
		if full {
			e.store.wake()
		}
	}()
}

// act carries out one confirmed action. It is marked before it begins, so that a crash leaves a question, not a second try.
func (e *engine) act(ctx context.Context, name, id string) {
	k := key(name)
	var a Action
	locale := ""
	err := e.store.update(k, func(t *Talk) error {
		x, p := t.action(id)
		if p == nil || p.State != actConfirmed {
			return fail("conflict", "not confirmed any more")
		}
		p.State, a, locale = actRunning, *p, x.Locale
		return nil
	})
	if err != nil {
		return
	}
	d := &desk{cfg: e.cfg, bus: e.bus}
	result, err := d.carry(context.WithoutCancel(ctx), &a, locale)
	state := actDone
	if err != nil {
		state, result = actFailed, e.cfg.line(err.Error(), 400)
	}
	_ = e.store.update(k, func(t *Talk) error {
		if _, p := t.action(id); p != nil {
			p.State, p.Result = state, result
		}
		return nil
	})
	e.bus.tell(newEvent("action."+state, name, fmt.Sprintf("%s: %s", a.Kind, state), map[string]any{"action": id, "kind": a.Kind, "args": idOnly(a), "by": a.By}))
}

// idOnly is the number an action works on, the only argument an event names.
func idOnly(a Action) any {
	var v idArgs
	if err := jsonInto(a.Args, &v); err != nil || v.ID == 0 {
		return nil
	}
	return v.ID
}

// problem is why a turn failed, in the human's words.
type problem struct{ key, why string }

func (p problem) Error() string { return p.key + ": " + p.why }

// turn answers one sentence. It writes down how far it is before each step that costs something.
func (e *engine) turn(ctx context.Context, name, id string) {
	k := key(name)
	t, err := e.store.load(k)
	if err != nil {
		return
	}
	x := t.turn(id)
	if x == nil || x.State != turnPending {
		return
	}
	end, err := time.Parse(time.RFC3339, x.Deadline)
	if err != nil {
		end = time.Now()
	}
	tctx, cancel := context.WithDeadline(ctx, end)
	defer cancel()
	var r reply
	var acts []*Action
	var left []string
	d := &desk{cfg: e.cfg, bus: e.bus, remote: e.cfg.remote(x)}
	began := time.Now()
	r, f, isLive, err := e.answer(tctx, d, t, x)
	if ctx.Err() != nil {
		return // the core stops: the next engine goes on from what is written down
	}
	if err == nil {
		// The answer is paid for: checking its actions gets a little time of its own.
		pctx, pcancel := context.WithTimeout(ctx, 20*time.Second)
		if f == nil { // the turn went on after a restart: only the list of possible actions is needed
			f = d.gather(pctx, "")
		}
		acts, left = d.propose(pctx, name, x, f, r)
		pcancel()
	}
	state := turnDone
	uerr := e.store.update(k, func(t *Talk) error {
		p := t.turn(id)
		if p == nil {
			return fail("not_found", "forgotten")
		}
		if p.State != turnPending {
			return fail("conflict", "closed already")
		}
		p.Stage = ""
		if err != nil {
			var pr problem
			if !errors.As(err, &pr) {
				pr = problem{"agent", err.Error()}
			}
			if tctx.Err() != nil && pr.key != "queued" {
				pr = problem{"late", ""}
			}
			state, p.Answer, p.Speech = turnFailed, "", ""
			p.State, p.Problem = state, pr.say(&e.cfg, p.Locale, time.Now())
			return nil
		}
		p.State, p.Actions, p.Problem = state, acts, describe(left)
		p.Answer = e.cfg.text(r.Answer, maxAnswer)
		if p.Speech = e.cfg.aloud(r.Speech); p.Speech == "" {
			p.Speech = speakable(p.Answer, maxSpeech)
		}
		for _, old := range t.Turns { // the same proposal again takes the place of the old one
			for _, a := range old.Actions {
				if old != p && a.State == actProposed && slices.ContainsFunc(acts, func(n *Action) bool { return n.Kind == a.Kind && string(n.Args) == string(a.Args) }) {
					a.State, a.Result = actExpired, tr(p.Locale, "result.again")
				}
			}
		}
		return nil
	})
	if uerr != nil {
		return
	}
	var names []string
	for _, a := range acts {
		names = append(names, a.Kind)
	}
	action := map[string]string{turnDone: "answered", turnFailed: "failed"}[state]
	e.bus.tell(newEvent(action, name, "a sentence was "+action, map[string]any{"turn": id, "proposed": names, "live": isLive, "took_ms": time.Since(began).Milliseconds()}))
}

// aloud is the spoken part as it is kept, early and in the end alike.
func (c *Config) aloud(s string) string { return speakable(c.text(s, maxAnswer), maxSpeech) }

// work is a job as the worker or the dispatcher shows it.
type work struct {
	ID     int64  `json:"id"`
	Job    int64  `json:"job"` // the dispatcher's: the worker's job behind it
	Status string `json:"status"`
	State  string `json:"state"`
	Tier   string `json:"tier"`
	Title  string `json:"title"`
	Error  string `json:"error"`
	Reason string `json:"reason"`
	// What stopped the job was a usage limit, and when it resets ("" = not said).
	Limit      bool      `json:"limit"`
	LimitUntil string    `json:"limit_until"`
	Attempts   []attempt `json:"attempts"` // the dispatcher's
}

// attempt is one try of the dispatcher.
type attempt struct {
	JobState   string `json:"job_state"`
	LimitUntil string `json:"limit_until"`
	LimitGuess bool   `json:"limit_guess"`
}

func (w work) job(via string) int64 {
	if via == viaDispatcher {
		return w.Job
	}
	return w.ID
}

func (e *engine) via() string {
	if e.cfg.Agent.Via == viaDispatcher {
		return e.cfg.Modules.Dispatcher
	}
	return e.cfg.Modules.Worker
}

func (e *engine) drop(id int64, why string) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if err := e.bus.cli(ctx, nil, e.via(), "", "cancel", num(id), "--reason", why); err != nil {
		e.log("job %d could not be cancelled: %v", id, e.cfg.line(err.Error(), 200))
	}
}

// answer gets the model's reply to x, from wherever the turn stands: in one job, or in two when the
// model first asks to look something up. The facts are nil when it went on after a restart.
func (e *engine) answer(ctx context.Context, d *desk, t *Talk, x *Turn) (r reply, f *facts, isLive bool, err error) {
	found := ""
	if e.cfg.Agent.Live && x.Stage == stageNew && x.Round == 0 {
		if r, f, found, err = e.liveAnswer(ctx, d, t, x); !errors.Is(err, errLive) {
			return r, f, true, err
		}
		if err := e.worker(ctx); err != nil {
			return r, f, false, err
		}
	}
	for {
		out, err := e.round(ctx, d, t, x, &f, found)
		if err != nil {
			return r, f, false, err
		}
		r, ok := parse(out)
		if !ok {
			return r, f, false, problem{"answer", ""}
		}
		if x.Round > 0 || len(r.Look) == 0 {
			if !r.final() {
				return r, f, false, problem{"answer", ""}
			}
			return r, f, false, nil
		}
		if f == nil {
			f = d.gather(ctx, x.Text)
		}
		found = d.look(ctx, r.Look, e.cfg.Prompt.MaxBytes*2/5)
		// Not written down yet: an engine that dies here looks again. The next job marks the round.
		x.Round, x.Stage = 1, ""
	}
}

// final reports an answer; what stands beside a "look" only says that it looks.
func (r reply) final() bool { return len(r.Look) == 0 && strings.TrimSpace(printable(r.Answer)) != "" }

// liveAnswer is answer with the program that stays. errLive means that the worker has to be asked, with found when
// something was looked up already. Nothing of it is written down but the beginning of the answer: an engine that dies
// in the middle leaves a turn that begins anew.
func (e *engine) liveAnswer(ctx context.Context, d *desk, t *Talk, x *Turn) (r reply, f *facts, found string, err error) {
	gctx, cancel := context.WithCancel(ctx)
	defer cancel()
	gathered := make(chan *facts, 1)
	go func() { gathered <- d.gather(gctx, x.Text) }() // it only reads, so it need not wait for the checks
	a, err := e.ready(ctx, d, true)
	if err != nil {
		return r, nil, "", err
	}
	if !a.can() {
		return r, <-gathered, "", errLive
	}
	p, err := e.lives.take(t.Name, e.cfg.remote(x), a, e.cfg.Agent.Model, e.cfg.Agent.Effort)
	if err != nil {
		return r, <-gathered, "", err
	}
	ok := false
	defer func() { e.lives.give(p, ok) }()
	f = <-gathered
	text, err := prompt(&e.cfg, t, x, f, "")
	if err != nil {
		return r, f, "", problem{"agent", err.Error()}
	}
	for {
		out, err := p.ask(ctx, text, e.watch(t.Name, x.ID))
		if err == nil {
			if r, ok = parse(out); !ok {
				err = errLive // the worker's try is the second chance
			}
		}
		if err != nil {
			e.log("no live answer, the worker is asked")
			e.speaking(t.Name, x.ID, "", "")
			return reply{}, f, found, errLive
		}
		if len(r.Look) == 0 || x.Round > 0 {
			if ok = r.final(); !ok {
				return r, f, found, problem{"answer", ""}
			}
			return r, f, found, nil
		}
		found = d.look(ctx, r.Look, e.cfg.Prompt.MaxBytes*2/5)
		x.Round = 1
		text = again(x, found)
	}
}

// watch shows an answer while it grows: its first sentence at once, more of it at most twice a second.
func (e *engine) watch(name, id string) func(answer string, whole bool, speech string) {
	var last time.Time
	had, said := "", ""
	return func(answer string, whole bool, speech string) {
		if time.Since(last) < liveStep {
			return
		}
		if speech != "" {
			speech = e.cfg.aloud(speech)
		}
		if part := e.cfg.shown(answer, whole); part != "" && (part != had || speech != said) {
			had, said, last = part, speech, time.Now()
			e.speaking(name, id, part, speech)
		}
	}
}

// speaking keeps what can be read already on the pending turn, "" takes it back, and tells who listens.
func (e *engine) speaking(name, id, answer, speech string) {
	changed := false
	err := e.store.update(key(name), func(t *Talk) error {
		if p := t.turn(id); p != nil && p.State == turnPending {
			changed = p.Answer != answer || p.Speech != speech
			p.Answer, p.Speech = answer, speech
		}
		return nil
	})
	if err == nil && changed && answer != "" {
		e.bus.tell(newEvent("speaking", name, "a part of an answer can be read", map[string]any{"turn": id, "bytes": len(answer)}))
	}
}

// round asks the model once and answers what it said.
func (e *engine) round(ctx context.Context, d *desk, t *Talk, x *Turn, f **facts, found string) (string, error) {
	k, title := key(t.Name), jobTitle+x.ID
	if x.Round > 0 {
		title += " again"
	}
	var w work
	switch x.Stage {
	case stageSending: // the last engine died while it asked: the job is taken over if it exists, never asked for again
		var list []work
		if err := e.bus.cli(ctx, &list, e.via(), "", "list", "--limit", "200"); err != nil {
			return "", problem{"restart", ""}
		}
		i := slices.IndexFunc(list, func(w work) bool { return w.Title == title })
		if i < 0 {
			return "", problem{"restart", ""}
		}
		w = list[i]
	case stageSent:
		w.ID = x.Job
	default:
		if *f == nil {
			if _, err := e.ready(ctx, d, false); err != nil {
				return "", err
			}
			*f = d.gather(ctx, x.Text)
		}
		p, err := prompt(&e.cfg, t, x, *f, found)
		if err != nil {
			return "", problem{"agent", err.Error()}
		}
		if err := e.stage(k, x, stageSending, 0); err != nil {
			return "", err
		}
		if w, err = e.send(ctx, title, p); err != nil {
			return "", err
		}
	}
	if x.Stage != stageSent {
		if err := e.stage(k, x, stageSent, w.ID); err != nil { // forgotten meanwhile
			e.drop(w.ID, "the conversation was forgotten")
			return "", err
		}
	}
	return e.follow(ctx, k, x.ID, w.ID)
}

func (e *engine) stage(k string, x *Turn, stage string, job int64) error {
	return e.store.update(k, func(t *Talk) error {
		p := t.turn(x.ID)
		if p == nil || p.State != turnPending {
			return fail("not_found", "forgotten")
		}
		p.Stage, p.Job, p.Round = stage, job, x.Round
		return nil
	})
}

// worker says why the worker cannot be asked now.
func (e *engine) worker(ctx context.Context) error {
	var st struct {
		Workers []string `json:"workers"`
	}
	if err := e.bus.cli(ctx, &st, e.cfg.Modules.Worker, "", "status"); err != nil {
		return problem{"module", err.Error()}
	}
	if len(st.Workers) == 0 {
		return problem{"module", "worker: no worker is running"}
	}
	return nil
}

// ready finds out what would keep an answer from coming before anything is sent. A live agent needs no worker.
func (e *engine) ready(ctx context.Context, d *desk, isLive bool) (a agent, err error) {
	if e.cfg.Agent.Via == viaDispatcher && e.cfg.Agent.Name == autoAgent {
		return a, e.worker(ctx) // the dispatcher knows the fleet, the allowance and who shares prompts
	}
	var wg sync.WaitGroup
	var werr, merr error
	var pools []pool
	wg.Add(2)
	go func() { defer wg.Done(); pools, merr = d.meter(ctx) }()
	go func() {
		defer wg.Done()
		if !isLive {
			werr = e.worker(ctx)
		}
	}()
	err = e.bus.cli(ctx, &a, e.cfg.Modules.Fleet, "", "show", e.cfg.Agent.Name)
	wg.Wait()
	if werr != nil {
		return a, werr
	}
	if err != nil {
		return a, problem{"model", err.Error()}
	}
	switch {
	case a.Tier != "read" || a.Access == "full":
		return a, problem{"model", a.Name + ": not a read-tier agent"}
	case a.Access == lookAccess:
		return a, problem{"model", a.Name + ": it reads the web or files; the assistant needs an agent without tools"}
	case !a.Found:
		return a, problem{"model", a.Name + ": " + a.Missing}
	case !a.private() && !e.cfg.Agent.Share:
		return a, problem{"shares", a.Name}
	}
	if merr != nil { // a fleet without its grants cannot say
		return a, nil
	}
	for _, p := range pools {
		if p.Pool == a.Pool && p.State == "out" {
			if until := p.until(); until != "" {
				return a, used(until)
			}
			if p.capped() {
				return a, problem{"cap", p.Why}
			}
			return a, used("")
		}
	}
	return a, nil
}

// send queues a job of a turn: a read-tier agent, no tools, no directory, no kept session.
func (e *engine) send(ctx context.Context, title, p string) (work, error) {
	a := e.cfg.Agent
	args := []string{"enqueue", a.Name, "--stdin", "--title", title, "--priority", "50"}
	if a.Via == viaDispatcher {
		args = append(args, "--role", "chat", "--needs", "none")
	}
	if a.Model != "" {
		args = append(args, "--model", a.Model)
	}
	if a.Effort != "" {
		args = append(args, "--effort", a.Effort)
	}
	var w work
	if err := e.bus.cli(ctx, &w, e.via(), p, args...); err != nil {
		return w, problem{"model", err.Error()}
	}
	switch {
	case w.Status == "waiting": // the dispatcher would try again in half an hour; nobody waits that long for an answer
		e.drop(w.ID, "no agent can answer now")
		return w, w.fault(w.Reason)
	case w.State == "failed" || w.State == "cancelled":
		return w, w.fault(w.Error)
	case w.Tier != "read":
		e.drop(w.ID, "the assistant uses read-tier agents only")
		return w, problem{"model", a.Name + ": not a read-tier agent"}
	case w.State == "pending_approval":
		e.drop(w.ID, "an answer cannot wait for a stamp")
		return w, problem{"stamp", ""}
	}
	return w, nil
}

// follow waits for the job of a turn and reads its answer.
func (e *engine) follow(ctx context.Context, k, turn string, id int64) (string, error) {
	var after int64
	for {
		var w work
		if err := e.bus.cli(ctx, &w, e.via(), "", "show", num(id)); err != nil {
			var r *refusal
			if ctx.Err() == nil && errors.As(err, &r) && r.code == 3 {
				return "", problem{"restart", ""}
			}
			if ctx.Err() == nil {
				pause(ctx, 2*time.Second)
			}
		}
		job := w.job(e.cfg.Agent.Via)
		if w.Status == "waiting" { // the dispatcher found nobody for its second try
			e.drop(id, "no agent can answer now")
			return "", w.fault(w.Reason)
		}
		switch w.State {
		case "done":
			var out struct {
				Output string `json:"output"`
			}
			if err := e.bus.cli(ctx, &out, e.cfg.Modules.Worker, "", "output", num(job)); err != nil {
				return "", problem{"agent", err.Error()}
			}
			return out.Output, nil
		case "failed", "cancelled":
			return "", w.fault(w.Error)
		}
		// Most of the wait: the log says when the job moves. Without the grant events.read it is asked again.
		quiet := time.Now()
		for ctx.Err() == nil && w.ID != 0 && time.Since(quiet) < 25*time.Second {
			seen, err := after, error(nil)
			if job != 0 {
				after, err = e.bus.news(ctx, job, after)
			}
			if job == 0 || err != nil {
				pause(ctx, 2*time.Second)
				break
			}
			if after != seen {
				break
			}
			if _, lerr := e.store.load(k); codeOf(lerr) == "not_found" && lerr != nil {
				break
			}
		}
		t, err := e.store.load(k)
		if codeOf(err) == "not_found" && err != nil || err == nil && t.turn(turn) == nil {
			e.drop(id, "the conversation was forgotten")
			return "", fail("not_found", "forgotten")
		}
		if ctx.Err() != nil {
			if errors.Is(ctx.Err(), context.DeadlineExceeded) {
				e.drop(id, "the answer took too long")
				if w.State == "queued" {
					return "", problem{"queued", ""}
				}
			}
			return "", problem{"late", ""}
		}
	}
}
