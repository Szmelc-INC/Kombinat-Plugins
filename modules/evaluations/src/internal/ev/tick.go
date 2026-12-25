package ev

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"time"
)

// me is this module as other modules see it: a job it asked for is a judge's.
const me = "module:evaluations"

// module is one run with its config, state and bus.
type module struct {
	c   Config
	s   store
	b   *bus
	log io.Writer
}

func open(log io.Writer) (*module, error) {
	c, err := loadConfig()
	if err != nil {
		return nil, err
	}
	s, err := openStore()
	return &module{c, s, newBus(), log}, err
}

func (m *module) note(format string, a ...any) {
	fmt.Fprintf(m.log, "evaluations: "+format+"\n", a...)
}

func (m *module) emit(action, subject, summary string, payload map[string]any) {
	if err := m.b.emit(action, subject, summary, payload); err != nil {
		m.note("event %s: %v", action, err)
	}
}

func subject(id int64) string { return fmt.Sprintf("job/%d", id) }

func (m *module) tell(e *Evaluation) {
	p := map[string]any{"job": e.Job, "agent": e.Agent, "state": e.State, "facts": e.Facts, "counts": e.Counts}
	if e.State != Settled {
		p["question"] = e.Question
		m.emit("open", subject(e.Job), fmt.Sprintf("job %d of %s: the sensors leave a question", e.Job, e.Agent), p)
		return
	}
	p["verdict"], p["by"], p["fixes"], p["notes"] = e.Verdict, e.By, e.Fixes, e.Notes
	if n := len(e.Previous); n > 0 {
		p["before"] = e.Previous[n-1]
	}
	if e.By == "judge" && e.Judge != nil {
		p["judge"], p["judge_job"] = e.Judge.Agent, e.Judge.Job
	}
	m.emit("verdict", subject(e.Job), fmt.Sprintf("job %d of %s: %s, by %s", e.Job, e.Agent, e.Verdict, e.By), p)
}

func (m *module) tellChanges(all []*Change) {
	for _, ch := range all {
		action := "regulated"
		if ch.Undoes != 0 {
			action = "undone"
		}
		m.emit(action, "agent/"+ch.Agent, fmt.Sprintf("quality of %s: %s -> %s", ch.Agent, number(ch.From), number(ch.To)),
			map[string]any{"change": ch.ID, "agent": ch.Agent, "from": ch.From, "to": ch.To, "why": ch.Why, "evidence": ch.Evidence, "undoes": ch.Undoes})
	}
}

func number(v *float64) string {
	if v == nil {
		return "none"
	}
	return fmt.Sprintf("%.2f", *v)
}

// read fetches a job and its answer from the worker.
func (m *module) read(ctx context.Context, id int64) (job, string, bool, error) {
	var j job
	if err := m.b.call(ctx, m.c.Modules.Worker, "", &j, "show", fmt.Sprint(id)); err != nil {
		if exitOf(err) == 3 {
			return j, "", false, fail("not_found", "the worker has no job %d", id)
		}
		return j, "", false, err
	}
	if j.State != "done" {
		return j, "", false, nil
	}
	var out struct {
		Output string `json:"output"`
	}
	err := m.b.call(ctx, m.c.Modules.Worker, "", &out, "output", fmt.Sprint(id))
	if exitOf(err) == 3 || errors.Is(err, errUnreadable) {
		return j, "", false, nil
	}
	return j, out.Output, err == nil, err
}

func (m *module) skipped(j job) bool {
	return j.RequestedBy == me || slices.Contains(m.c.Scan.SkipRequesters, j.RequestedBy) || slices.Contains(m.c.Scan.SkipAgents, j.Agent)
}

// evaluate lets the sensors look at one finished job.
func (m *module) evaluate(ctx context.Context, j job, output string, readable bool, now time.Time) *Evaluation {
	r := m.c.sense(ctx, j, output, readable)
	e := &Evaluation{Job: j.ID, Agent: j.Agent, Pool: j.Adapter, Title: m.c.line(j.Title, 200), RequestedBy: j.RequestedBy, Finished: j.Finished,
		At: now, State: Open, Fixes: []string{}, Question: r.Question, Facts: r.Facts, Commits: r.Commits, Counts: r.Counts}
	return e.with(r)
}

func (e *Evaluation) with(r reading) *Evaluation {
	if r.Verdict != "" {
		e.Fixes = r.Fixes
	}
	e.Verdict = r.Verdict
	return e
}

// add keeps an evaluation; a verdict of the sensors settles it.
func (d *doc) add(e *Evaluation, keep int, now time.Time) {
	if verdict := e.Verdict; verdict != "" {
		e.Verdict = ""
		d.settle(e, verdict, "sensors", e.Fixes, "", now)
	}
	d.put(e, keep)
}

// tick reads what finished, follows the judge, starts at most one judge and
// lets the regulator look. A run lasts 30 s at most, so it stops taking up
// work early; the next tick goes on.
func (m *module) tick() (map[string]any, error) {
	unlock, err := m.s.lock("tick.lock", false)
	if err != nil {
		return nil, err
	}
	defer unlock()
	begun := time.Now()
	ctx, cancel := context.WithTimeout(context.Background(), 26*time.Second)
	defer cancel()
	soon := func(d time.Duration) bool { return time.Since(begun) < d }

	seen, err := m.scan(ctx, soon)
	if err == nil {
		err = m.follow(ctx)
	}
	started := ""
	if err == nil && soon(12*time.Second) {
		started, err = m.startJudge(ctx)
	}
	var changes []*Change
	problem := ""
	if err != nil {
		problem = m.c.line(err.Error(), 300)
	}
	if uerr := m.s.update(func(d *doc) error {
		d.LastTick, d.Problem = time.Now().UTC(), problem
		changes = d.regulate(m.c, time.Now().UTC())
		return nil
	}); uerr != nil {
		return nil, uerr
	}
	m.tellChanges(changes)
	return map[string]any{"evaluated": seen, "judge": started, "changes": len(changes)}, err
}

// scan evaluates the jobs that finished since the last tick. The first tick
// only remembers where the log stands: old work costs nothing.
func (m *module) scan(ctx context.Context, soon func(time.Duration) bool) (int, error) {
	d, err := m.s.read()
	if err != nil {
		return 0, err
	}
	if !d.Based {
		last, err := m.b.workerEvents(ctx, m.c.Modules.Worker, 0, 1)
		if err != nil {
			return 0, err
		}
		return 0, m.s.update(func(d *doc) error {
			d.Based = true
			if len(last) > 0 {
				d.Cursor = last[len(last)-1].ID
			}
			return nil
		})
	}
	got, err := m.b.workerEvents(ctx, m.c.Modules.Worker, d.Cursor, 500)
	if err != nil {
		return 0, err
	}
	looked, seen, cursor := 0, 0, d.Cursor
	for _, ev := range got {
		id, ok := ev.Payload["job"].(float64)
		if !ok || id < 1 || (ev.Action != m.c.Modules.Worker+".done" && ev.Action != m.c.Modules.Worker+".failed") {
			cursor = ev.ID
			continue
		}
		if looked == m.c.Scan.Batch || !soon(8*time.Second) {
			break
		}
		looked++
		// An event only points to a job: the worker says what is true about it.
		var fresh *Evaluation
		j, output, readable, err := m.read(ctx, int64(id))
		switch {
		case codeOf(err) == "not_found" || errors.Is(err, errUnreadable):
			m.note("job %d is left out: %v", int64(id), err)
		case err != nil:
			return seen, err
		case j.finished() && !m.skipped(j):
			fresh = m.evaluate(ctx, j, output, readable, time.Now().UTC())
		}
		added := false
		if err := m.s.update(func(d *doc) error {
			d.Cursor = ev.ID
			if fresh != nil && !slices.Contains(d.JudgeJobs, fresh.Job) {
				if old := d.find(fresh.Job); old == nil || old.Finished != fresh.Finished {
					d.add(fresh, m.c.Keep.Evaluations, time.Now().UTC())
					added = true
				}
			}
			return nil
		}); err != nil {
			return seen, err
		}
		cursor = ev.ID
		if added {
			seen++
			m.tell(fresh)
		}
	}
	if cursor == d.Cursor {
		return seen, nil
	}
	return seen, m.s.update(func(d *doc) error { d.Cursor = max(d.Cursor, cursor); return nil })
}

// follow reads the judge's job. Its answer settles the evaluation, or costs
// one try; a job nobody ran in time is taken back.
func (m *module) follow(ctx context.Context) error {
	d, err := m.s.read()
	if err != nil {
		return err
	}
	for _, e := range d.Evaluations {
		if e.State != Judging || e.Judge == nil {
			continue
		}
		run := *e.Judge
		var r ruling
		why, refused := "", false
		if run.Job == 0 {
			// The tick that asked for it was stopped in between.
			why = "its job was never confirmed"
		} else {
			j, output, _, err := m.read(ctx, run.Job)
			late := time.Since(run.Started) > time.Duration(m.c.Judge.GiveUpMinutes)*time.Minute
			switch {
			case codeOf(err) == "not_found" || errors.Is(err, errUnreadable):
				why = "its job is gone"
			case err != nil:
				return err
			case j.State == "done":
				if r, err = m.c.parseRuling(output, run.Ticket); err != nil {
					why = err.Error()
				}
			case j.State == "failed" || j.State == "cancelled":
				why, refused = "its job ended as "+j.State, j.State == "cancelled"
			case late:
				if err := m.b.call(ctx, m.c.Modules.Worker, "", &struct{}{}, "cancel", fmt.Sprint(run.Job), "--reason", "nobody ran it in time"); err != nil {
					m.note("cancelling judge job %d: %v", run.Job, err)
				}
				why = "nobody ran its job in time"
			default:
				continue
			}
		}
		var now *Evaluation
		if err := m.s.update(func(d *doc) error {
			x := d.find(e.Job)
			// The human may have decided meanwhile.
			if x == nil || x.State != Judging || x.Judge == nil || x.Judge.Ticket != run.Ticket {
				return nil
			}
			x.Judge.Ticket = ""
			if why == "" {
				d.settle(x, r.Verdict, "judge", r.Fixes, r.Notes, time.Now().UTC())
			} else {
				x.State, x.Tried, x.Refused = Open, append(x.Tried, run.Agent), refused
				x.Waiting = m.c.line("the judge "+run.Agent+" gave no verdict: "+why, 300)
				x.Judge = nil
			}
			now = x
			return nil
		}); err != nil {
			return err
		}
		if now != nil && why == "" {
			m.tell(now)
		} else if now != nil {
			m.emit("judge.failed", subject(e.Job), fmt.Sprintf("job %d: the judge %s gave no verdict", e.Job, run.Agent),
				map[string]any{"job": e.Job, "judge": run.Agent, "judge_job": run.Job, "why": why})
		}
	}
	return nil
}

const day = 24 * time.Hour

func (d *doc) usedToday(now time.Time) int {
	d.JudgeRuns = slices.DeleteFunc(d.JudgeRuns, func(t time.Time) bool { return now.Sub(t) >= day })
	return len(d.JudgeRuns)
}

// waits says whether an evaluation can still get a judge by itself.
func (c Config) waits(e *Evaluation, now time.Time) bool {
	return e.State == Open && !e.Refused && len(e.Tried) < c.Judge.MaxTries && now.Sub(e.At) < time.Duration(c.Judge.MaxAgeHours)*time.Hour
}

// startJudge asks for one judge, for the oldest question that can have one.
func (m *module) startJudge(ctx context.Context) (string, error) {
	d, err := m.s.read()
	if err != nil || !m.c.Judge.Enabled {
		return "", err
	}
	now := time.Now().UTC()
	if d.usedToday(now) >= m.c.Judge.PerDay || slices.ContainsFunc(d.Evaluations, func(e *Evaluation) bool { return e.State == Judging }) {
		return "", nil
	}
	waiting := slices.DeleteFunc(slices.Clone(d.Evaluations), func(e *Evaluation) bool { return !m.c.waits(e, now) })
	if len(waiting) == 0 {
		return "", nil
	}
	var registry struct {
		Agents []fleetAgent `json:"agents"`
	}
	if err := m.b.call(ctx, m.c.Modules.Fleet, "", &registry, "agents"); err != nil {
		return "", err
	}
	reasons := map[int64]string{}
	defer func() {
		// Why each question waits; only news is written.
		if len(reasons) > 0 {
			if err := m.s.update(func(d *doc) error {
				for id, why := range reasons {
					if x := d.find(id); x != nil && x.State == Open {
						x.Waiting = why
					}
				}
				return nil
			}); err != nil {
				m.note("%v", err)
			}
		}
	}()
	out := m.spentPools(ctx)
	for _, e := range waiting {
		a, why := m.c.pickJudge(e, registry.Agents, out)
		if why != "" {
			reasons[e.Job] = why
			continue
		}
		j, output, readable, err := m.read(ctx, e.Job)
		if codeOf(err) == "not_found" || (err == nil && (!readable || j.Finished != e.Finished)) {
			reasons[e.Job] = "the worker no longer has the job's answer"
			continue
		}
		if err != nil {
			return "", err
		}
		return a.Name, m.ask(ctx, e.Job, a, j, output)
	}
	return "", nil
}

// spentPools asks the fleet's meter which pools have no allowance left. The
// meter is optional: without it nothing is known to be spent.
func (m *module) spentPools(ctx context.Context) map[string]bool {
	var meter struct {
		Pools []struct {
			Pool  string `json:"pool"`
			State string `json:"state"`
		} `json:"pools"`
	}
	out := map[string]bool{}
	if err := m.b.call(ctx, m.c.Modules.Fleet, "", &meter, "meter"); err != nil {
		m.note("the fleet's meter: %v", err)
	}
	for _, p := range meter.Pools {
		out[p.Pool] = p.State == "out"
	}
	return out
}

// ask queues the judge's job at the worker, whose tiers and approvals apply.
// The day's budget is spent before the call, so a crash never makes it free.
func (m *module) ask(ctx context.Context, id int64, a fleetAgent, j job, output string) error {
	ticket := random()
	prompt := m.c.buildPrompt(j, output, m.c.sense(ctx, j, output, true), ticket)
	mine := false
	if err := m.s.update(func(d *doc) error {
		x, now := d.find(id), time.Now().UTC()
		if x == nil || x.State != Open || d.usedToday(now) >= m.c.Judge.PerDay {
			return nil
		}
		d.JudgeRuns = append(d.JudgeRuns, now)
		x.State, x.Waiting, x.Judge = Judging, "", &JudgeRun{Agent: a.Name, Pool: a.pool(), Ticket: ticket, Started: now}
		mine = true
		return nil
	}); err != nil || !mine {
		return err
	}
	var queued struct {
		ID    int64  `json:"id"`
		State string `json:"state"`
	}
	err := m.b.call(ctx, m.c.Modules.Worker, prompt, &queued, "enqueue", a.Name, "--stdin", "--title", fmt.Sprintf("Judge job %d", id))
	kept := false
	if uerr := m.s.update(func(d *doc) error {
		if err == nil {
			d.JudgeJobs = append(d.JudgeJobs, queued.ID)
			if n := len(d.JudgeJobs) - 1000; n > 0 {
				d.JudgeJobs = d.JudgeJobs[n:]
			}
		}
		x := d.find(id)
		if x == nil || x.State != Judging || x.Judge == nil || x.Judge.Ticket != ticket {
			return nil
		}
		if err != nil {
			x.State, x.Judge, x.Tried = Open, nil, append(x.Tried, a.Name)
			x.Waiting = m.c.line("the worker refused the judge "+a.Name+": "+err.Error(), 300)
			return nil
		}
		x.Judge.Job, kept = queued.ID, true
		return nil
	}); uerr != nil {
		return uerr
	}
	if err != nil {
		m.emit("judge.failed", subject(id), fmt.Sprintf("job %d: the judge %s could not be asked", id, a.Name),
			map[string]any{"job": id, "judge": a.Name, "why": m.c.line(err.Error(), 300)})
		return nil
	}
	if !kept {
		// The human decided while the job was being queued.
		m.cancelJudge(ctx, queued.ID)
		return nil
	}
	m.emit("judge.started", subject(id), fmt.Sprintf("job %d: %s judges it", id, a.Name),
		map[string]any{"job": id, "judge": a.Name, "pool": a.pool(), "judge_job": queued.ID, "state": queued.State})
	return nil
}

func (m *module) cancelJudge(ctx context.Context, id int64) {
	if id == 0 || os.Getenv("KOMBINAT_BUS") == "" {
		return
	}
	if err := m.b.call(ctx, m.c.Modules.Worker, "", &struct{}{}, "cancel", fmt.Sprint(id), "--reason", "the human decided"); err != nil {
		m.note("cancelling judge job %d: %v", id, err)
	}
}
