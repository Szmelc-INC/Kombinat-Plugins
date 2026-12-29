package as

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"
)

// plan is an action with checked arguments, in this module's own words.
type plan struct {
	args    any // the arguments in their final form
	title   string
	details string
	risk    string
	seen    string // what it works on, as it is now
	do      func(ctx context.Context) (result string, err error)
}

// kind is one entry of the closed list. plan runs twice: when the model proposes, to check
// the arguments and to word the action, and again right before it is carried out.
type kind struct {
	module func(c *Config) string
	gated  bool   // the module decides by its own gate who may do it
	args   string // for the prompt
	help   string
	plan   func(ctx context.Context, d *desk, locale string, raw json.RawMessage) (*plan, error)
}

const (
	riskLow  = "low"
	riskHigh = "high"
)

var kinds map[string]kind

func init() { // the plans need the table's own names
	tasks := func(c *Config) string { return c.Modules.Tasks }
	worker := func(c *Config) string { return c.Modules.Worker }
	proposals := func(c *Config) string { return c.Modules.Proposals }
	schedule := func(c *Config) string { return c.Modules.Schedule }
	workflows := func(c *Config) string { return c.Modules.Workflows }
	kinds = map[string]kind{
		"task.add":         {tasks, false, `{"title": "one line", "note": "optional, what exactly to do", "status": "idea or planned"}`, "adds a task", planAdd},
		"task.move":        {tasks, false, `{"id": 1, "status": "idea, planned, done or dropped"}`, "moves a task", planMove},
		"task.send":        {worker, false, `{"id": 1, "agent": "a name from agents, or auto", "look": false}`, "gives a task to an agent now; auto picks one, and look = true with auto picks one that searches the web or reads the folders opened to it: use it when the task needs facts from there", planSend},
		"job.cancel":       {worker, false, `{"id": 1}`, "stops a job that waits or runs", planCancel},
		"proposal.approve": {proposals, true, `{"id": 1}`, "approves a new proposal, so that it goes on the schedule", planVerdict("approve")},
		"proposal.reject":  {proposals, true, `{"id": 1, "reason": "the human's reason"}`, "rejects a new proposal; ask for the reason when there is none", planVerdict("reject")},
		"schedule.hold":    {schedule, true, `{"id": 1}`, "holds one planned slot of the schedule", planSlot("hold")},
		"schedule.resume":  {schedule, true, `{"id": 1}`, "puts a held slot back on the schedule", planSlot("resume")},
		"workflow.pause":   {workflows, true, `{"id": 1}`, "pauses a running workflow", planRun("pause", "running")},
		"workflow.resume":  {workflows, true, `{"id": 1}`, "goes on with a paused workflow", planRun("resume", "paused")},
		"workflow.stop":    {workflows, true, `{"id": 1}`, "ends a workflow for good", planRun("stop", "running", "paused")},
	}
}

// kindNames is the closed list in the order in which it is shown.
func kindNames() []string {
	return []string{"task.add", "task.move", "task.send", "job.cancel", "proposal.approve", "proposal.reject", "schedule.hold", "schedule.resume", "workflow.pause", "workflow.resume", "workflow.stop"}
}

// wrong is a refusal the human reads: the arguments make no sense here.
func wrong(locale, key string, kv ...string) error {
	return failure{"invalid", tr(locale, "wrong."+key, kv...)}
}

func hash(parts ...any) string {
	sum := sha256.Sum256([]byte(jsonOf(parts)))
	return hex.EncodeToString(sum[:])
}

// digest is what the human confirms: these words for exactly this action.
func (a *Action) digest() string {
	return hash(a.ID, a.Kind, string(a.Args), a.Title, a.Details, a.Risk, a.Expires, a.Seen)
}

func num(n int64) string { return strconv.FormatInt(n, 10) }

// or stands a dash in for a value nobody gave.
func or(s string) string {
	if s == "" || s == "0" {
		return "—"
	}
	return s
}

type idArgs struct {
	ID int64 `json:"id"`
}

func oneID(locale string, raw json.RawMessage) (int64, error) {
	var a idArgs
	if strict(raw, &a) != nil || a.ID < 1 {
		return 0, wrong(locale, "args")
	}
	return a.ID, nil
}

// find words a missing thing for the human; other trouble stays as it is.
func find(err error, locale, what string, id int64) error {
	var r *refusal
	if errors.As(err, &r) && r.code == 3 {
		return wrong(locale, "none", "what", tr(locale, "what."+what), "id", num(id))
	}
	return err
}

func quoted(l, s string) string { return tr(l, "quote", "text", s) }

// ---- tasks ---------------------------------------------------------------------------------

func planAdd(_ context.Context, d *desk, l string, raw json.RawMessage) (*plan, error) {
	var a struct {
		Title  string `json:"title"`
		Note   string `json:"note"`
		Status string `json:"status"`
	}
	if strict(raw, &a) != nil {
		return nil, wrong(l, "args")
	}
	if a.Status == "" {
		a.Status = "idea"
	}
	title := d.cfg.line(a.Title, 1000)
	note := d.cfg.text(a.Note, 100000)
	switch {
	case title == "" || len(title) > 200 || len(note) > 4000: // whole or not at all: nothing the human cannot see
		return nil, wrong(l, "long")
	case a.Status != "idea" && a.Status != "planned":
		return nil, wrong(l, "args")
	}
	a.Title, a.Note = title, note
	details := tr(l, "act.add.details", "title", quoted(l, title), "status", tr(l, "task."+a.Status))
	if note != "" {
		details += "\n" + tr(l, "act.add.note", "note", note)
	}
	return &plan{args: a, title: tr(l, "act.add.title", "title", quoted(l, clip(title, 120))), details: details, risk: riskLow, seen: "new", do: func(ctx context.Context) (string, error) {
		body := row{}
		if note != "" {
			body["summary"] = note
		}
		var doc struct {
			Task task `json:"task"`
		}
		err := d.bus.api(ctx, &doc, d.cfg.Modules.Tasks, map[string]any{"op": "add", "title": title, "status": a.Status, "body": body})
		return tr(l, "act.add.done", "id", num(doc.Task.ID)), err
	}}, nil
}

func planMove(ctx context.Context, d *desk, l string, raw json.RawMessage) (*plan, error) {
	var a struct {
		ID     int64  `json:"id"`
		Status string `json:"status"`
	}
	// queued, running and failed are the worker's words about its own jobs.
	if strict(raw, &a) != nil || a.ID < 1 || !slices.Contains([]string{"idea", "planned", "done", "dropped"}, a.Status) {
		return nil, wrong(l, "args")
	}
	t, err := d.task(ctx, a.ID)
	if err != nil {
		return nil, find(err, l, "task", a.ID)
	}
	if t.Status == a.Status {
		return nil, wrong(l, "same", "id", num(a.ID), "status", tr(l, "task."+a.Status))
	}
	title := quoted(l, d.cfg.line(t.Title, 200))
	return &plan{args: a, title: tr(l, "act.move.title", "id", num(a.ID), "status", tr(l, "task."+a.Status)),
		details: tr(l, "act.move.details", "id", num(a.ID), "title", title, "from", tr(l, "task."+t.Status), "to", tr(l, "task."+a.Status)),
		risk:    riskLow, seen: hash(t.Title, t.Status), do: func(ctx context.Context) (string, error) {
			err := d.bus.api(ctx, nil, d.cfg.Modules.Tasks, map[string]any{"op": "update", "id": a.ID, "status": a.Status})
			return tr(l, "act.move.done", "id", num(a.ID), "status", tr(l, "task."+a.Status)), err
		}}, nil
}

// planSend names the agent before the human confirms. With auto the dispatcher is asked whom it would
// take now, and gets the work itself: it tries another agent after a failure and waits out a usage
// limit. A named agent gets the task at the worker, which reads it itself.
func planSend(ctx context.Context, d *desk, l string, raw json.RawMessage) (*plan, error) {
	var a struct {
		ID    int64  `json:"id"`
		Agent string `json:"agent"`
		Look  bool   `json:"look,omitempty"`
	}
	if strict(raw, &a) != nil || a.ID < 1 {
		return nil, wrong(l, "args")
	}
	t, err := d.task(ctx, a.ID)
	if err != nil {
		return nil, find(err, l, "task", a.ID)
	}
	if t.Status == "queued" || t.Status == "running" {
		return nil, wrong(l, "busy", "id", num(a.ID))
	}
	auto := a.Agent == "" || a.Agent == autoAgent
	if a.Look && (!auto || !d.has(d.cfg.Modules.Dispatcher)) {
		return nil, wrong(l, "args") // a named agent has its own access, and only the dispatcher knows who can look
	}
	if auto {
		if a.Agent, err = d.pick(ctx, a.Look); err != nil {
			return nil, wrong(l, "nobody", "why", d.cfg.line(err.Error(), 200))
		}
		auto = d.has(d.cfg.Modules.Dispatcher) // without it the assistant's own agent stands in
	}
	if d.has(d.cfg.Modules.Dispatcher) { // work that waits there leaves no mark on the task
		var open []struct {
			Task   string `json:"task"`
			Status string `json:"status"`
		}
		if err := d.bus.cli(ctx, &open, d.cfg.Modules.Dispatcher, "", "list", "--status", "waiting"); err == nil {
			for _, o := range open {
				if o.Task == num(a.ID) {
					return nil, wrong(l, "waits", "id", num(a.ID))
				}
			}
		}
	}
	if !nameRe.MatchString(a.Agent) {
		return nil, wrong(l, "args")
	}
	var ag agent
	if err := d.bus.cli(ctx, &ag, d.cfg.Modules.Fleet, "", "show", a.Agent); err != nil {
		var r *refusal
		if errors.As(err, &r) && r.code == 3 {
			return nil, wrong(l, "agent", "agent", a.Agent)
		}
		return nil, err
	}
	if !ag.Found {
		return nil, wrong(l, "agent", "agent", a.Agent)
	}
	details := tr(l, "act.send.details", "id", num(a.ID), "title", quoted(l, d.cfg.line(t.Title, 200)), "agent", a.Agent)
	full := ag.Access == "full" || ag.Tier != "read"
	if full {
		details += "\n" + tr(l, "act.send.full")
	} else if ag.Access == lookAccess {
		details += "\n" + tr(l, "act.send.look")
	} else {
		details += "\n" + tr(l, "act.send.read")
	}
	if !ag.private() {
		details += "\n" + tr(l, "act.send.shares")
	}
	if o := d.cfg.text(t.order(), 1500); o != "" {
		details += "\n" + tr(l, "act.send.order") + "\n" + o
	} else {
		details += "\n" + tr(l, "act.send.empty")
	}
	if auto {
		details += "\n" + tr(l, "act.send.auto")
		title := tr(l, "act.send.title", "id", num(a.ID), "agent", a.Agent)
		a.Agent = autoAgent
		return &plan{args: a, title: title, details: details, risk: riskHigh, seen: hash(t.Title, t.Status, t.Body, autoAgent, a.Look), do: func(ctx context.Context) (string, error) {
			return d.dispatch(ctx, l, t, a.Look)
		}}, nil
	}
	return &plan{args: a, title: tr(l, "act.send.title", "id", num(a.ID), "agent", a.Agent), details: details, risk: riskHigh,
		seen: hash(t.Title, t.Status, t.Body, ag.Tier, ag.Access, ag.Shares), do: func(ctx context.Context) (string, error) {
			var j job
			if err := d.bus.cli(ctx, &j, d.cfg.Modules.Worker, "", "enqueue", a.Agent, "--task", num(a.ID)); err != nil {
				return "", err
			}
			if j.State == "pending_approval" {
				return tr(l, "act.send.stamp", "job", num(j.ID), "approval", num(j.Approval)), nil
			}
			return tr(l, "act.send.done", "job", num(j.ID)), nil
		}}, nil
}

// needs are the dispatcher's words for the work: an agent that answers in words, or one that may also look things up.
func needs(look bool) []string {
	if look {
		return []string{"--role", "research", "--needs", "read"}
	}
	return []string{"--role", "write", "--needs", "none"}
}

// dispatch hands a task to the dispatcher.
func (d *desk) dispatch(ctx context.Context, l string, t task, look bool) (string, error) {
	var w work
	if err := d.bus.cli(ctx, &w, d.cfg.Modules.Dispatcher, t.prompt(), append([]string{"enqueue", autoAgent, "--stdin", "--task", num(t.ID),
		"--title", clip(d.cfg.line(t.Title, 1000), 120)}, needs(look)...)...); err != nil {
		return "", err
	}
	switch {
	case w.State == "failed" || w.State == "cancelled":
		return "", fmt.Errorf("%s", d.cfg.line(w.Error, 300))
	case w.Status == "waiting":
		return tr(l, "act.send.waits"), nil
	case w.State == "pending_approval":
		return tr(l, "act.send.gated", "job", num(w.Job)), nil
	}
	return tr(l, "act.send.done", "job", num(w.Job)), nil
}

// pick asks the dispatcher for an agent that answers in words or, with look, reads first; work in files needs a directory,
// which no module but the human gives.
func (d *desk) pick(ctx context.Context, look bool) (string, error) {
	if !d.has(d.cfg.Modules.Dispatcher) {
		if d.cfg.Agent.Name != autoAgent {
			return d.cfg.Agent.Name, nil
		}
		return "", fmt.Errorf("the dispatcher is off")
	}
	var doc struct {
		Pick struct {
			Agent string `json:"agent"`
		} `json:"pick"`
	}
	if err := d.bus.cli(ctx, &doc, d.cfg.Modules.Dispatcher, "", append([]string{"pick"}, needs(look)...)...); err != nil {
		return "", err
	}
	return doc.Pick.Agent, nil
}

func planCancel(ctx context.Context, d *desk, l string, raw json.RawMessage) (*plan, error) {
	id, err := oneID(l, raw)
	if err != nil {
		return nil, err
	}
	var j job
	if err := d.bus.cli(ctx, &j, d.cfg.Modules.Worker, "", "show", num(id)); err != nil {
		return nil, find(err, l, "job", id)
	}
	if !slices.Contains([]string{"pending_approval", "queued", "running"}, j.State) {
		return nil, wrong(l, "over", "id", num(id))
	}
	details := tr(l, "act.cancel.details", "id", num(id), "title", quoted(l, d.cfg.line(j.Title, 200)), "agent", d.cfg.line(j.Agent, 64), "state", tr(l, "job."+j.State))
	return &plan{args: idArgs{id}, title: tr(l, "act.cancel.title", "id", num(id)), details: details, risk: riskHigh, seen: hash(j.Title, j.Agent), do: func(ctx context.Context) (string, error) {
		var after job
		if err := d.bus.cli(ctx, &after, d.cfg.Modules.Worker, "", "cancel", num(id), "--reason", "the human, through the assistant"); err != nil {
			return "", err
		}
		if after.State == "running" {
			return tr(l, "act.cancel.soon", "id", num(id)), nil
		}
		return tr(l, "act.cancel.done", "id", num(id)), nil
	}}, nil
}

// ---- decisions other modules leave to their own gates ---------------------------------------

type planner = func(ctx context.Context, d *desk, l string, raw json.RawMessage) (*plan, error)

func planVerdict(verb string) planner {
	return func(ctx context.Context, d *desk, l string, raw json.RawMessage) (*plan, error) {
		var a struct {
			ID     int64  `json:"id"`
			Reason string `json:"reason,omitempty"`
		}
		if strict(raw, &a) != nil || a.ID < 1 || (verb == "approve" && a.Reason != "") {
			return nil, wrong(l, "args")
		}
		if a.Reason = d.cfg.line(a.Reason, 10000); verb == "reject" && (len(a.Reason) < 3 || len(a.Reason) > 500) {
			return nil, wrong(l, "reason")
		}
		var p proposal
		if err := d.bus.cli(ctx, &p, d.cfg.Modules.Proposals, "", "show", num(a.ID)); err != nil {
			return nil, find(err, l, "proposal", a.ID)
		}
		if p.Status != "new" {
			return nil, wrong(l, "decided", "id", num(a.ID))
		}
		details := tr(l, "act.proposal.details", "id", num(a.ID), "title", quoted(l, d.cfg.line(p.Title, 300)), "effort", or(d.cfg.line(p.Effort, 10)), "impact", or(num(p.Impact)))
		for _, x := range []struct{ key, v string }{{"summary", p.Summary}, {"first", p.FirstStep}, {"project", p.Project}, {"reason", a.Reason}} {
			if v := d.cfg.text(x.v, 2100); v != "" {
				details += "\n" + tr(l, "act.proposal."+x.key, "text", v)
			}
		}
		args, risk := []string{verb, num(a.ID)}, riskHigh
		if verb == "reject" {
			args, risk = append(args, "--reason", a.Reason), riskLow
		}
		return &plan{args: a, title: tr(l, "act."+verb+".title", "id", num(a.ID)), details: details, risk: risk, seen: hash(p), do: func(ctx context.Context) (string, error) {
			return tr(l, "act."+verb+".done", "id", num(a.ID)), d.bus.cli(ctx, nil, d.cfg.Modules.Proposals, "", args...)
		}}, nil
	}
}

func planSlot(verb string) planner {
	from := map[string]string{"hold": "planned", "resume": "held"}[verb]
	return func(ctx context.Context, d *desk, l string, raw json.RawMessage) (*plan, error) {
		id, err := oneID(l, raw)
		if err != nil {
			return nil, err
		}
		var s slot
		if err := d.bus.cli(ctx, &s, d.cfg.Modules.Schedule, "", "show", num(id)); err != nil {
			return nil, find(err, l, "slot", id)
		}
		if s.Status != from {
			return nil, wrong(l, "slot", "id", num(id))
		}
		return &plan{args: idArgs{id}, title: tr(l, "act."+verb+".title", "id", num(id)),
			details: tr(l, "act.slot.details", "id", num(id), "title", quoted(l, d.cfg.line(s.Title, 300)), "at", or(iso(s.At)), "proposal", num(s.Proposal)),
			risk:    map[string]string{"hold": riskLow, "resume": riskHigh}[verb], seen: hash(s.Title, s.Status, s.Proposal), do: func(ctx context.Context) (string, error) {
				return tr(l, "act."+verb+".done", "id", num(id)), d.bus.cli(ctx, nil, d.cfg.Modules.Schedule, "", verb, num(id))
			}}, nil
	}
}

func planRun(verb string, from ...string) planner {
	return func(ctx context.Context, d *desk, l string, raw json.RawMessage) (*plan, error) {
		id, err := oneID(l, raw)
		if err != nil {
			return nil, err
		}
		var r wfRun
		if err := d.bus.api(ctx, &r, d.cfg.Modules.Workflows, map[string]any{"op": "get", "id": id}); err != nil {
			return nil, find(err, l, "workflow", id)
		}
		if !slices.Contains(from, r.Status) {
			return nil, wrong(l, "workflow", "id", num(id))
		}
		return &plan{args: idArgs{id}, title: tr(l, "act."+verb+".run.title", "id", num(id)),
			details: tr(l, "act.run.details", "id", num(id), "title", quoted(l, d.cfg.line(r.Title, 300)), "done", num(r.Done), "total", num(r.Total)) + "\n" + tr(l, "act."+verb+".run.means"),
			risk:    map[string]string{"pause": riskLow, "resume": riskHigh, "stop": riskHigh}[verb], seen: hash(r.Title, r.Status), do: func(ctx context.Context) (string, error) {
				return tr(l, "act."+verb+".run.done", "id", num(id)), d.bus.api(ctx, nil, d.cfg.Modules.Workflows, map[string]any{"op": verb, "id": id})
			}}, nil
	}
}

// ---- from the model's answer to proposals, and from a confirmation to the deed ----------------

// propose checks what the model wants. What fails is left out with the reason, never repaired.
func (d *desk) propose(ctx context.Context, name string, x *Turn, f *facts, r reply) (acts []*Action, problems []string) {
	l := x.Locale
	out := func(why string) { problems = append(problems, tr(l, "problem.action", "why", why)) }
	for i, p := range r.Actions {
		if i >= d.cfg.Actions.Max {
			out(tr(l, "wrong.many", "max", strconv.Itoa(d.cfg.Actions.Max)))
			break
		}
		if !f.offers(p.Kind) {
			out(tr(l, "wrong.kind"))
			continue
		}
		pl, err := kinds[p.Kind].plan(ctx, d, l, p.Args)
		if err != nil {
			out(d.cfg.line(err.Error(), 300))
			continue
		}
		args := json.RawMessage(jsonOf(pl.args))
		if slices.ContainsFunc(acts, func(a *Action) bool { return a.Kind == p.Kind && string(a.Args) == string(args) }) {
			continue
		}
		a := &Action{ID: newID("a", name), Kind: p.Kind, Args: args, Title: pl.title, Details: pl.details, Risk: pl.risk, State: actProposed,
			Expires: stamp(time.Now().Add(time.Duration(d.cfg.Actions.ValidMinutes) * time.Minute)), Seen: pl.seen}
		a.Digest = a.digest()
		acts = append(acts, a)
	}
	return acts, problems
}

// carry does one confirmed action, if what it works on is still what the human saw.
func (d *desk) carry(ctx context.Context, a *Action, l string) (result string, err error) {
	ctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	if d.on, _, err = d.bus.running(ctx); err != nil {
		return "", err
	}
	k, ok := kinds[a.Kind]
	if !ok || !slices.Contains(d.cfg.Actions.Allow, a.Kind) {
		return "", wrong(l, "kind")
	}
	p, err := k.plan(ctx, d, l, a.Args)
	if err != nil {
		return "", err
	}
	if p.seen != a.Seen || jsonOf(p.args) != string(a.Args) {
		return "", wrong(l, "changed")
	}
	return p.do(ctx)
}

func describe(problems []string) string { return strings.Join(problems, "\n") }
