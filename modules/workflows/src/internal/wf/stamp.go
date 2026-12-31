package wf

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"
)

// One approval for a whole run (gates.run_stamp). The worker resolves every step
// itself, shows all of them to the human once, and measures each job against
// what it showed; this module only says which step a job belongs to. Where the
// worker gives no such approval, jobs ask one by one, as without the setting.

// RunStamp is what a run knows of its approval at the worker.
type RunStamp struct {
	ID      int64             `json:"approval,omitempty"`
	State   string            `json:"state,omitempty"` // "" = still to be asked for
	Cover   map[string]string `json:"cover,omitempty"` // step id → how its jobs start: run, none, own or error
	Until   string            `json:"until,omitempty"`
	MaxJobs int               `json:"max_jobs,omitempty"`
	Asked   string            `json:"asked_at,omitempty"`
	Tries   int               `json:"tries,omitempty"` // questions in a row that found no answer
	Doubt   string            `json:"doubt,omitempty"` // why the worker refused a job under it: look before the next one
	Error   string            `json:"error,omitempty"`
}

const (
	stampPending = "pending" // waits for the human
	stampActive  = "active"  // covers jobs
	stampNone    = "none"    // no job of this run waits for a stamp
	stampOff     = "off"     // the worker gives none, so every job asks for itself
)

// stampTries is how often, 15 seconds apart, the engine asks a worker that does
// not answer. Then jobs ask for themselves, and one that cannot says why, as
// without the setting.
const stampTries = 8

// live reports whether the worker may still hold it.
func (x *RunStamp) live() bool {
	if x == nil || x.ID == 0 {
		return false
	}
	until, err := time.Parse(time.RFC3339, x.Until)
	return err != nil || time.Now().Before(until)
}

// unstamp gives the approval of a run up: nothing starts under it any more, and
// Unstamp stays until the worker knows.
func (r *Run) unstamp() {
	if x := r.Stamp; x != nil && x.State != stampNone && x.State != stampOff {
		r.Unstamp++
	}
	r.Stamp = nil
}

// askAnew lets what the worker could not give before be asked for once more:
// the human just did something about the run.
func (r *Run) askAnew() {
	if r.Stamp == nil {
		return
	}
	if r.Stamp.Asked = ""; r.Stamp.State == stampOff {
		r.Stamp = nil
	}
}

// under says how the next job of a step starts: under the approval with this
// number, without one of the run (0), or not yet.
func (e *engine) under(r *Run, s *Step) (stamp int64, hold bool) {
	if !e.c.Gates.RunStamp {
		return 0, false
	}
	if r.Stamp == nil || (r.Stamp.State == stampOff && !e.off[r.ID]) {
		r.Stamp = &RunStamp{} // settle asks for it, also when this very step does not need it
	}
	x := r.Stamp
	if e.module(r, s) != e.c.Modules.Worker || x.State == stampOff {
		return 0, false // nobody has seen yet whom the dispatcher will pick
	}
	if x.State == "" || x.Doubt != "" {
		return 0, true
	}
	switch x.Cover[s.ID] {
	case "run":
		return x.ID, x.State != stampActive
	case "none":
		return 0, false
	}
	// The worker could not tell then what this step runs. Perhaps it can by now.
	if at, err := time.Parse(time.RFC3339, x.Asked); err != nil || time.Since(at) > time.Minute {
		x.State = ""
		return 0, true
	}
	return 0, false
}

// ---- what to ask the worker --------------------------------------------------------------

type stampPlan struct {
	Run     string      `json:"run"`
	Title   string      `json:"title"`
	MaxJobs int         `json:"max_jobs"`
	Locale  string      `json:"locale"`
	Steps   []stampStep `json:"steps"`
}

type stampStep struct {
	ID     string `json:"id"`
	Title  string `json:"title"`
	Agent  string `json:"agent"` // "" = picked when its turn comes
	Model  string `json:"model"`
	Effort string `json:"effort"`
	Dir    string `json:"dir"`
	Tools  string `json:"tools"`
}

// plan says what the jobs of a run ask for, the way order says it for each of
// them; "" when no step names its agent.
func (e *engine) plan(r *Run) string {
	p := stampPlan{Run: strconv.FormatInt(r.ID, 10), Title: r.Title, MaxJobs: max(1, r.Budget-r.Jobs), Locale: e.c.Output.Locale}
	var add func(steps []Step)
	add = func(steps []Step) {
		for i := range steps {
			s := &steps[i]
			if s.kind() == "agent" {
				full := s.Needs == "full"
				x := stampStep{ID: s.ID, Title: s.title(), Agent: r.agent(e.c, s.Agent, full), Model: s.Model, Effort: s.Effort, Tools: s.Tools}
				if x.Agent == "auto" {
					x.Agent = ""
				}
				if full {
					x.Dir = r.Dir
				}
				p.Steps = append(p.Steps, x)
			}
			add(s.Steps)
		}
	}
	add(r.Definition.Steps)
	if r.Coord != nil {
		s := r.coordStep()
		s.Title = e.t("ui.coordinator")
		add([]Step{*s})
	}
	if !slices.ContainsFunc(p.Steps, func(x stampStep) bool { return x.Agent != "" }) {
		return ""
	}
	raw, _ := json.Marshal(p)
	return string(raw)
}

// stampCall is one thing to settle with the worker about the approval of a run.
type stampCall struct {
	run, id int64
	plan    string // ask for it with this; "" = only look
	end     int    // take it back; what Run.Unstamp was
}

type stampSaid struct {
	call  stampCall
	stamp *workerStamp // nil = no job of the run needs one
	cover map[string]string
	no    bool // the worker gives none, however often it is asked
	err   error
}

// settle names what has to be asked now.
func (e *engine) settle(r *Run, hot map[int64]bool) (q stampCall, ok bool) {
	q = stampCall{run: r.ID}
	if !e.c.Gates.RunStamp {
		r.unstamp() // the setting was turned off
	}
	waited := func(d time.Duration) bool { return time.Since(e.polled[q.key()]) >= d }
	x := r.Stamp
	switch {
	case r.Unstamp != 0: // first, so that it never takes back the next one
		q.end = r.Unstamp
		return q, waited(20 * time.Second)
	case x == nil || !r.active():
		return q, false
	case r.Status == runRunning && (x.State == "" || x.Doubt != ""):
		q.id = x.ID
		if !waited(15 * time.Second) {
			return q, false // the last question found no answer
		}
		if q.plan = e.plan(r); q.plan == "" {
			*x = RunStamp{State: stampNone}
			return q, false
		}
		r.Asking = true
		return q, true
	case x.State == stampPending || x.State == stampActive:
		// One that covers jobs is looked at when the log says that it changed; else the worker's refusal does.
		q.id = x.ID
		return q, hot == nil || hot[-x.ID] || (x.State == stampPending && waited(time.Duration(e.c.Engine.RecheckSeconds)*time.Second))
	}
	return q, false
}

func (q stampCall) key() string {
	if q.end != 0 {
		return fmt.Sprintf("unstamp %d", q.run)
	}
	return fmt.Sprintf("stamp %d", q.run)
}

// ---- what the worker answers --------------------------------------------------------------

// workerStamp is the approval of a run in the worker's words.
type workerStamp struct {
	ID      int64  `json:"approval"`
	State   string `json:"state"` // pending, active or ended
	End     string `json:"end"`   // refused, taken, time, replaced, off or lost
	Reason  string `json:"reason"`
	Until   string `json:"until"`
	MaxJobs int    `json:"max_jobs"`
}

// stamp settles one call. Asking twice does no harm: a run whose steps did not
// change gets the approval it has.
func (b *bus) stamp(ctx context.Context, worker string, q stampCall) (o stampSaid) {
	o.call = q
	say := func(stdin string, args ...string) (code int, out string) {
		res, err := b.run(ctx, worker, append([]string{"--json", "runstamp"}, args...), stdin)
		if o.err = err; err == nil && res.ExitCode != 0 {
			o.err = res.refusal(worker)
		}
		return res.ExitCode, res.Stdout
	}
	read := func(out string, v any) {
		if o.err == nil {
			if err := json.Unmarshal([]byte(out), v); err != nil {
				o.err = fmt.Errorf("%w: %s gave no approval: %w", errUnknown, worker, err)
			}
		}
	}
	if q.end != 0 {
		code, _ := say("", "end", "--run", strconv.FormatInt(q.run, 10), "--reason", "the run is over or its human took it back")
		if code == 2 { // a worker from before these approvals gave none
			o.err = nil
		}
		return o
	}
	if q.id != 0 {
		code, out := say("", "show", strconv.FormatInt(q.id, 10))
		if code == 3 {
			o.stamp, o.err = &workerStamp{ID: q.id, State: "ended", End: "lost", Reason: o.err.Error()}, nil
			return o
		}
		o.stamp = &workerStamp{}
		if read(out, o.stamp); o.err != nil || q.plan == "" || o.stamp.State == "ended" {
			return o
		}
	}
	code, out := say(q.plan, "ask", "--stdin")
	o.no = o.err != nil && (code == 2 || code == 5)
	var doc struct {
		Stamp *workerStamp `json:"stamp"`
		Steps []struct {
			ID    string `json:"id"`
			Cover string `json:"cover"`
		} `json:"steps"`
	}
	read(out, &doc)
	o.stamp, o.cover = doc.Stamp, map[string]string{}
	for _, s := range doc.Steps {
		o.cover[s.ID] = s.Cover
	}
	return o
}

// stamped notes what the worker said.
func (e *engine) stamped(r *Run, o *stampSaid) {
	x, q := r.Stamp, o.call
	if o.err != nil && !o.no {
		e.log("run %d: its approval: %v", r.ID, o.err)
	} else if o.stamp == nil || o.stamp.State != stampPending {
		delete(e.polled, q.key()) // the next question need not wait
	}
	r.Asking = false
	if q.end != 0 && o.err == nil && r.Unstamp == q.end {
		r.Unstamp = 0
	}
	if q.end != 0 || x == nil {
		return // given up while the question was on its way: Unstamp takes back what came of it
	}
	off := func(why string) {
		r.unstamp()
		r.Stamp = &RunStamp{State: stampOff, Error: line(why, 500)}
		e.off[r.ID] = true
	}
	switch {
	case o.no:
		off(o.err.Error())
	case o.err != nil:
		x.Error = line(o.err.Error(), 500) // the steps wait, and it is asked again in a moment
		if q.plan != "" {
			if x.Tries++; x.Tries >= stampTries {
				off(x.Error)
			}
		}
	case o.stamp == nil:
		if x.ID != 0 {
			r.unstamp()
		}
		r.Stamp = &RunStamp{State: stampNone, Cover: o.cover, Asked: now()}
	case o.stamp.State == "ended":
		r.Stamp = nil
		switch o.stamp.End {
		case "refused", "taken":
			e.unwanted(r, o.stamp)
		case "off", "lost":
			off(o.stamp.Reason)
		} // its time is over, or another one took its place: asked for when the next job needs it
	case q.plan != "" && x.Doubt != "" && x.ID == o.stamp.ID && o.stamp.State == stampActive:
		off(x.Doubt) // it stands as it was, and still the worker refuses a job under it
	default:
		x.ID, x.State, x.Until, x.MaxJobs, x.Error = o.stamp.ID, o.stamp.State, o.stamp.Until, o.stamp.MaxJobs, ""
		if q.plan != "" { // a mere look answers no doubt
			x.Cover, x.Asked, x.Doubt, x.Tries = o.cover, now(), "", 0
		}
	}
}

// unwanted pauses a run whose approval was refused or taken back. Nothing asks
// for another one by itself: that is for the human's resume.
func (e *engine) unwanted(r *Run, s *workerStamp) {
	if r.Status != runRunning {
		return
	}
	_, words, said := strings.Cut(s.Reason, ": ") // what the human added
	if said {
		words = ": " + words
	}
	r.Status, r.Error = runPaused, line(e.t("stamp."+s.End, "{why}", words), 700)
	ev := newEvent(r, "paused", "", "Workflow paused: "+r.Title)
	ev.Payload["error"], ev.level, ev.text = "its approval was refused or taken back", "attention", e.t("notify.stamp")
	e.events = append(e.events, ev)
}

// doubt makes the engine look at the approval before it sends more under it.
func (e *engine) doubt(r *Run, stamp int64, why string) {
	if r.Stamp != nil && r.Stamp.ID == stamp {
		r.Stamp.Doubt = line(why, 300)
		delete(e.polled, stampCall{run: r.ID}.key())
	}
}

// back gives a step, or the coordinator, whose job never ran its turn again.
func (r *Run) back(st *StepState, coord bool) {
	r.Jobs--
	st.Job, st.Status = nil, stReady
	if coord {
		r.Coord.Queue, r.Coord.Told = append(r.Coord.Told, r.Coord.Queue...), nil
	}
}

// ---- when the human ends it ---------------------------------------------------------------

// release tells the worker at once that the approval of a run is over. When the
// worker does not answer, or the engine is just asking for one, the engine sees
// to it.
func (s Store) release(c Config, r *Run) (*Run, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	q := stampCall{run: r.ID, end: r.Unstamp}
	if o := newBus().stamp(ctx, c.Modules.Worker, q); o.err != nil {
		return r, o.err
	}
	return s.change(r.ID, func(x *Run) error {
		if x.Unstamp == q.end && !x.Asking {
			x.Unstamp = 0
		}
		return nil
	})
}

// orphan sees to it that no approval outlives a run that is about to be removed.
func (s Store) orphan(c Config, id int64) error {
	r, err := s.read(id)
	if err != nil || !r.ended() || (r.Unstamp == 0 && !r.Stamp.live()) {
		return err
	}
	r, err = s.change(id, func(x *Run) error {
		if x.ended() {
			x.unstamp()
		}
		return nil
	})
	if err == nil && r.Unstamp != 0 {
		r, err = s.release(c, r)
	}
	if err == nil && r.Unstamp != 0 {
		err = errors.New("it is just being asked for")
	}
	if err != nil {
		return fail("conflict", "the approval of run %d is not taken back yet, so the run stays; try again in a moment: %v", id, err)
	}
	return nil
}
