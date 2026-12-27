package dp

import (
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// Module is one run of the cli with its config, state and caller.
type Module struct {
	Cfg   Config
	Store Store
	Bus   *Bus
	Actor string
	Human bool
	Logf  func(string, ...any)
}

type event struct {
	Action  string
	Subject string
	Summary string
	Payload map[string]any
}

func (m *Module) emit(evs []event) {
	for _, e := range evs {
		if err := m.Bus.Emit(e); err != nil {
			m.Logf("event %s: %v", e.Action, err)
		}
	}
}

func short(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && s[n]&0xC0 == 0x80 {
		n--
	}
	return s[:n] + "…"
}

// ---- the fleet --------------------------------------------------------------------------

// Snapshot reads the fleet: its agents and the allowance meter are required,
// who is busy and the statistics only add to the score.
func (m *Module) Snapshot() (Snapshot, error) {
	var s Snapshot
	if !m.Bus.Has() {
		return s, fail(exitConfig, "no module bus: run through kombinat with the grants (config/core.toml: modules.grants = [\"dispatcher:*\"])")
	}
	var ag struct {
		Agents []FleetAgent `json:"agents"`
	}
	if err := m.Bus.CallJSON(m.Cfg.Modules.Fleet, &ag, "agents", "--all"); err != nil {
		return s, fmt.Errorf("fleet agents: %w", err)
	}
	var me struct {
		Pools []FleetPool `json:"pools"`
	}
	if err := m.Bus.CallJSON(m.Cfg.Modules.Fleet, &me, "meter"); err != nil {
		return s, fmt.Errorf("fleet meter: %w", err)
	}
	s.Agents, s.Pools = ag.Agents, me.Pools
	if err := m.Bus.CallJSON(m.Cfg.Modules.Fleet, &s.Busy, "now"); err != nil {
		s.Notes = append(s.Notes, "no load: fleet now: "+short(err.Error(), 200))
	}
	var st struct {
		Agents []FleetStat `json:"agents"`
	}
	if err := m.Bus.CallJSON(m.Cfg.Modules.Fleet, &st, "stats", "--days", "14"); err != nil {
		s.Notes = append(s.Notes, "no success rates: fleet stats: "+short(err.Error(), 200))
	}
	s.Stats = st.Agents
	return s, nil
}

// ---- the view callers see ------------------------------------------------------------------

// View is a dispatch as a caller sees it: the fields of a worker job (id,
// state, tier, error), so a module that queued at the worker can queue here.
// The id is the dispatch's and stays the same across retries on other agents.
type View struct {
	*Dispatch
	State string `json:"state"`
	Agent string `json:"agent,omitempty"`
	Job   int64  `json:"job,omitempty"`
	Tier  string `json:"tier,omitempty"`
	Error string `json:"error,omitempty"`
}

// ViewOf maps a dispatch to its caller view: waiting reads as queued, sent as its job's state.
func ViewOf(d *Dispatch) View {
	v := View{Dispatch: d, State: d.Status}
	if a := d.last(); a != nil {
		v.Agent, v.Job, v.Tier, v.Error = a.Agent, a.Job, a.Tier, a.Error
	}
	switch d.Status {
	case StWaiting:
		v.State = "queued"
	case StSent:
		v.State = d.last().JobState
	case StFailed, StCancelled:
		v.Error = d.Reason
	}
	return v
}

// ---- queueing ------------------------------------------------------------------------------

// Request is one piece of work to dispatch.
type Request struct {
	Agent    string // m.Cfg.Auto = the dispatcher picks; anything else = the caller chose it
	Title    string
	Prompt   string
	Need     Need
	Params   map[string]string
	Priority string
	Task     string
	Dir      string // a working directory the caller gave; the worker checks it and stamps every job
}

// Enqueue records the work and hands it to an agent at once when one can
// take it; otherwise it waits and is tried again by show and tick.
func (m *Module) Enqueue(r Request, now time.Time) (View, error) {
	if r.Need.Hold != "" {
		return View{}, fail(exitConflict, "not queued: %s", r.Need.Hold)
	}
	if !m.Bus.Has() {
		return View{}, fail(exitConfig, "no module bus: run through kombinat with the grants (config/core.toml: modules.grants = [\"dispatcher:*\"])")
	}
	var out View
	var evs []event
	err := m.Store.Update(func(doc *storeDoc) (bool, error) {
		d := &Dispatch{ID: doc.NextID, Title: r.Title, Status: StWaiting, Need: r.Need, Params: r.Params, Priority: r.Priority, Task: r.Task, Dir: r.Dir,
			PromptBytes: len(r.Prompt), Attempts: []Attempt{}, NextTry: stamp(now), RequestedBy: m.Actor, Created: stamp(now)}
		if r.Agent != m.Cfg.Auto {
			d.Forced = r.Agent
		}
		if err := m.Store.SaveOrder(d.ID, r.Prompt); err != nil {
			return false, err
		}
		doc.NextID++
		note := fmt.Sprintf("role %s, complexity %d, needs %s", d.Need.Role, d.Need.Complexity, d.Need.Needs)
		if d.Forced != "" {
			note += ", agent " + d.Forced + " chosen by the caller"
		}
		if d.Dir != "" {
			note += ", in " + d.Dir
		}
		d.step(now, m.Actor, "queue", note)
		doc.Dispatches = append(doc.Dispatches, d)
		evs = append(evs, dispEvent("dispatcher.queued", d, fmt.Sprintf("Queued dispatch %d %q (%s)", d.ID, short(d.Title, 80), note), nil))
		evs = append(evs, m.advance(d, now)...)
		doc.trim(m.Cfg.Keep.Dispatches)
		out = ViewOf(d)
		return true, nil
	})
	m.emit(evs)
	return out, err
}

func dispEvent(action string, d *Dispatch, summary string, extra map[string]any) event {
	p := map[string]any{"dispatch": d.ID, "title": d.Title, "status": d.Status, "need": d.Need, "attempts": len(d.Attempts), "requested_by": d.RequestedBy}
	if d.Forced != "" {
		p["forced"] = d.Forced
	}
	if d.Dir != "" {
		p["dir"] = d.Dir
	}
	for k, v := range extra {
		p[k] = v
	}
	return event{Action: action, Subject: "dispatch/" + strconv.FormatInt(d.ID, 10), Summary: summary, Payload: p}
}

// finish closes a dispatch for good and drops its work order.
func (m *Module) finish(d *Dispatch, now time.Time, status, reason string) {
	d.Status, d.Reason, d.Finished, d.NextTry = status, reason, stamp(now), ""
	m.Store.DropOrder(d.ID)
}

func (m *Module) canRetry(d *Dispatch) bool {
	return d.Forced == "" && len(d.Attempts) < m.Cfg.Retry.MaxAttempts
}

// advance moves one open dispatch on: reads its job at the worker, retries a
// failed one on another agent, and sends a waiting one when an agent can take
// it. Called under the store's lock; returns the events to emit.
func (m *Module) advance(d *Dispatch, now time.Time) []event {
	var evs []event
	for range m.Cfg.Retry.MaxAttempts + 2 {
		switch d.Status {
		case StSent:
			a := d.last()
			var j struct {
				ID    int64  `json:"id"`
				State string `json:"state"`
				Tier  string `json:"tier"`
				Error string `json:"error"`
			}
			if err := m.Bus.CallJSON(m.Cfg.Modules.Worker, &j, "show", strconv.FormatInt(a.Job, 10)); err != nil {
				var re *RunError
				if errors.As(err, &re) && re.Code == exitNotFound {
					// The worker no longer knows the job: nothing will ever finish it.
					why := fmt.Sprintf("job %d is gone at the worker", a.Job)
					a.JobState = "gone"
					m.finish(d, now, StFailed, why)
					d.step(now, m.Actor, "fail", why)
					return append(evs, dispEvent("dispatcher.failed", d, fmt.Sprintf("Dispatch %d failed: %s", d.ID, why),
						map[string]any{"agent": a.Agent, "job": a.Job, "reason": why}))
				}
				m.Logf("dispatch %d, job %d: %v", d.ID, a.Job, err)
				return evs
			}
			if j.State != a.JobState {
				a.JobState, a.Tier, d.Updated = j.State, j.Tier, stamp(now)
			}
			switch j.State {
			case "done":
				m.finish(d, now, StDone, "")
				d.step(now, m.Actor, "done", fmt.Sprintf("job %d at %s", a.Job, a.Agent))
				return append(evs, dispEvent("dispatcher.done", d, fmt.Sprintf("Dispatch %d done by %s (job %d)", d.ID, a.Agent, a.Job),
					map[string]any{"agent": a.Agent, "job": a.Job}))
			case "cancelled":
				a.Error = short(j.Error, 300)
				m.finish(d, now, StCancelled, "job "+strconv.FormatInt(a.Job, 10)+" was cancelled at the worker")
				d.step(now, m.Actor, "cancel", d.Reason)
				return append(evs, dispEvent("dispatcher.cancelled", d, fmt.Sprintf("Dispatch %d cancelled: %s", d.ID, d.Reason),
					map[string]any{"agent": a.Agent, "job": a.Job, "reason": d.Reason}))
			case "failed":
				a.Error = short(j.Error, 300)
				if !m.canRetry(d) {
					why := fmt.Sprintf("job %d at %s failed", a.Job, a.Agent)
					if a.Error != "" {
						why += ": " + a.Error
					}
					if d.Forced != "" {
						why += " (the caller chose the agent: no retry elsewhere)"
					}
					m.finish(d, now, StFailed, why)
					d.step(now, m.Actor, "fail", why)
					return append(evs, dispEvent("dispatcher.failed", d, fmt.Sprintf("Dispatch %d failed: %s", d.ID, short(why, 200)),
						map[string]any{"agent": a.Agent, "job": a.Job, "reason": why}))
				}
				d.Status, d.NextTry = StWaiting, stamp(now)
				d.step(now, m.Actor, "retry", fmt.Sprintf("job %d at %s failed: %s", a.Job, a.Agent, a.Error))
				continue
			default:
				return evs
			}
		case StWaiting:
			if t, ok := parseStamp(d.NextTry); ok && now.Before(t) {
				return evs
			}
			ev, again := m.send(d, now)
			evs = append(evs, ev...)
			if !again {
				return evs
			}
		default:
			return evs
		}
	}
	return evs
}

// send picks an agent and queues the work there. again: the worker refused
// that agent and another may be tried at once.
func (m *Module) send(d *Dispatch, now time.Time) ([]event, bool) {
	prompt, err := m.Store.Order(d.ID)
	if err != nil {
		why := "the work order is gone: " + short(err.Error(), 200)
		m.finish(d, now, StFailed, why)
		d.step(now, m.Actor, "fail", why)
		return []event{dispEvent("dispatcher.failed", d, fmt.Sprintf("Dispatch %d failed: %s", d.ID, why), map[string]any{"reason": why})}, false
	}
	var exclude []string
	failed := 0
	for _, a := range d.Attempts {
		exclude = append(exclude, a.Agent)
		failed++
	}
	snap, err := m.Snapshot()
	var p Pick
	if err == nil {
		p, err = m.Cfg.Choose(snap, d.Need, PickOpts{Forced: d.Forced, Exclude: exclude, Attempt: failed, Params: d.Params})
	}
	if err != nil {
		return m.postpone(d, now, err.Error()), false
	}
	params := map[string]string{}
	for _, a := range snap.Agents {
		if a.Name == p.Agent {
			for k, v := range p.Params {
				if (k == "model" && v != a.Model) || (k == "effort" && v != a.Effort) {
					params[k] = v
				}
			}
		}
	}
	args := []string{"--json", "enqueue", p.Agent, "--stdin", "--title", d.Title}
	for _, k := range []string{"model", "effort"} {
		if v := params[k]; v != "" {
			args = append(args, "--"+k, v)
		}
	}
	if d.Priority != "" {
		args = append(args, "--priority", d.Priority)
	}
	if d.Task != "" {
		args = append(args, "--task", d.Task)
	}
	if d.Dir != "" {
		args = append(args, "--dir", d.Dir)
	}
	at := Attempt{Agent: p.Agent, Entry: p.Entry, Pool: p.Pool, Params: params, Score: p.Score, Parts: p.Parts, Reason: p.Reason, At: stamp(now)}
	out, err := m.Bus.RunCLI(m.Cfg.Modules.Worker, args, prompt)
	var job struct {
		ID    int64  `json:"id"`
		State string `json:"state"`
		Tier  string `json:"tier"`
	}
	if err == nil {
		if jerr := json.Unmarshal([]byte(out), &job); jerr != nil || job.ID == 0 {
			err = errors.New("the worker's answer to enqueue holds no job")
		}
	}
	var re *RunError
	if err != nil && !errors.As(err, &re) {
		// The bus itself failed: nothing was queued, try again later.
		return m.postpone(d, now, "worker: "+err.Error()), false
	}
	if err != nil {
		at.JobState, at.Error = "refused", short(re.Msg, 300)
		d.Attempts = append(d.Attempts, at)
		d.step(now, m.Actor, "refused", fmt.Sprintf("the worker refused %s: %s", p.Agent, at.Error))
		if !dirRefusal(d, re) && m.canRetry(d) {
			return nil, true
		}
		why := fmt.Sprintf("the worker refused %s: %s", p.Agent, at.Error)
		m.finish(d, now, StFailed, why)
		d.step(now, m.Actor, "fail", why)
		return []event{dispEvent("dispatcher.failed", d, fmt.Sprintf("Dispatch %d failed: %s", d.ID, short(why, 200)),
			map[string]any{"agent": p.Agent, "reason": why})}, false
	}
	at.Job, at.JobState, at.Tier = job.ID, job.State, job.Tier
	d.Attempts = append(d.Attempts, at)
	d.Status, d.Reason, d.NextTry, d.Postpones = StSent, "", "", 0
	d.step(now, m.Actor, "send", fmt.Sprintf("job %d at %s: %s", job.ID, p.Agent, p.Reason))
	return []event{dispEvent("dispatcher.sent", d, fmt.Sprintf("Sent dispatch %d %q to %s as job %d (attempt %d, score %g)", d.ID, short(d.Title, 80), p.Agent, job.ID, len(d.Attempts), p.Score),
		map[string]any{"agent": p.Agent, "entry": p.Entry, "pool": p.Pool, "params": params, "score": p.Score, "parts": p.Parts,
			"required_tier": p.Required, "reason": p.Reason, "job": job.ID, "job_state": job.State, "attempt": len(d.Attempts)})}, false
}

// postpone: nobody can take it now; try again later, or fail after retry.max_postpones.
func (m *Module) postpone(d *Dispatch, now time.Time, why string) []event {
	why = short(why, 600)
	d.Postpones++
	if d.Postpones > m.Cfg.Retry.MaxPostpones {
		reason := fmt.Sprintf("blocked after %d tries: %s", d.Postpones, why)
		m.finish(d, now, StFailed, reason)
		d.step(now, m.Actor, "fail", reason)
		return []event{dispEvent("dispatcher.failed", d, fmt.Sprintf("Dispatch %d failed: %s", d.ID, short(reason, 200)), map[string]any{"reason": reason})}
	}
	next := now.Add(time.Duration(m.Cfg.Retry.PostponeMinutes) * time.Minute)
	d.Reason, d.NextTry = why, stamp(next)
	d.step(now, m.Actor, "postpone", why)
	return []event{dispEvent("dispatcher.postponed", d, fmt.Sprintf("Dispatch %d waits until %s: %s", d.ID, d.NextTry, short(why, 200)),
		map[string]any{"reason": why, "next_try": d.NextTry, "postpones": d.Postpones})}
}

// ---- following and the human's hands -------------------------------------------------------

// Show advances one dispatch and returns it.
func (m *Module) Show(id int64, now time.Time) (View, error) {
	var out View
	var evs []event
	err := m.Store.Update(func(doc *storeDoc) (bool, error) {
		d := doc.find(id)
		if d == nil {
			return false, fail(exitNotFound, "no dispatch %d", id)
		}
		before, _ := json.Marshal(d)
		if Open(d.Status) && m.Bus.Has() {
			evs = m.advance(d, now)
		}
		after, _ := json.Marshal(d)
		out = ViewOf(d)
		return string(before) != string(after), nil
	})
	m.emit(evs)
	return out, err
}

// TickResult is what one pass over the open dispatches did.
type TickResult struct {
	Checked int      `json:"checked"`
	Changed []int64  `json:"changed"`
	Events  []string `json:"events"`
}

// Tick advances every open dispatch that is due.
func (m *Module) Tick(now time.Time) (TickResult, error) {
	res := TickResult{Changed: []int64{}, Events: []string{}}
	if !m.Bus.Has() {
		return res, fail(exitConfig, "no module bus: tick needs the grant modules.call (config/core.toml: modules.grants = [\"dispatcher:*\"])")
	}
	var evs []event
	err := m.Store.Update(func(doc *storeDoc) (bool, error) {
		changed := false
		for _, d := range doc.Dispatches {
			if !Open(d.Status) {
				continue
			}
			res.Checked++
			before, _ := json.Marshal(d)
			ev := m.advance(d, now)
			after, _ := json.Marshal(d)
			if string(before) != string(after) {
				changed = true
				res.Changed = append(res.Changed, d.ID)
			}
			evs = append(evs, ev...)
		}
		return changed, nil
	})
	for _, e := range evs {
		res.Events = append(res.Events, e.Summary)
	}
	m.emit(evs)
	return res, err
}

// Cancel takes an open dispatch off for good; a job in flight is cancelled at the worker first.
func (m *Module) Cancel(id int64, reason string, now time.Time) (View, error) {
	var out View
	var evs []event
	err := m.Store.Update(func(doc *storeDoc) (bool, error) {
		d := doc.find(id)
		if d == nil {
			return false, fail(exitNotFound, "no dispatch %d", id)
		}
		if !m.Human && m.Actor != d.RequestedBy {
			return false, fail(exitDenied, "cancel is the human's or the caller's that queued it (%s): %s may not", d.RequestedBy, m.Actor)
		}
		if !Open(d.Status) {
			return false, fail(exitConflict, "dispatch %d is %s already", id, d.Status)
		}
		if d.Status == StSent {
			a := d.last()
			args := []string{"--json", "cancel", strconv.FormatInt(a.Job, 10)}
			if reason != "" {
				args = append(args, "--reason", reason)
			}
			if _, err := m.Bus.RunCLI(m.Cfg.Modules.Worker, args, ""); err != nil {
				return false, fail(exitConflict, "job %d at the worker: %v", a.Job, err)
			}
			a.JobState = "cancelled"
		}
		why := "cancelled by " + m.Actor
		if reason != "" {
			why += ": " + reason
		}
		m.finish(d, now, StCancelled, why)
		d.step(now, m.Actor, "cancel", reason)
		evs = append(evs, dispEvent("dispatcher.cancelled", d, fmt.Sprintf("Dispatch %d cancelled: %s", d.ID, why), map[string]any{"reason": why}))
		out = ViewOf(d)
		return true, nil
	})
	m.emit(evs)
	return out, err
}

// dirRefusal reports whether the worker refused the dispatch's directory, not
// the agent: the worker's config (workdir.actors, workdir.roots, the guarded
// Kombinat root) or the path itself, which another agent would meet the same
// way. Such a refusal ends the dispatch instead of trying every full agent.
func dirRefusal(d *Dispatch, re *RunError) bool {
	if d.Dir == "" || (re.Code != exitUsage && re.Code != exitConfig) {
		return false
	}
	_, msg, ok := strings.Cut(re.Msg, ": ") // the worker prints "worker: ERROR"
	if !ok {
		msg = re.Msg
	}
	return strings.HasPrefix(msg, "--dir") || strings.HasPrefix(msg, "workdir.")
}
