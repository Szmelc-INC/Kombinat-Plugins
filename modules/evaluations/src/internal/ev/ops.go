package ev

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"
	"time"
)

// request is one call; every op uses the fields it names in MODULE.md.
type request struct {
	Op      string   `json:"op"`
	Job     int64    `json:"job"`
	Change  int64    `json:"change"`
	State   string   `json:"state"`
	Verdict string   `json:"verdict"`
	Agent   string   `json:"agent"`
	Limit   int      `json:"limit"`
	Fixes   []string `json:"fixes"`
	Notes   string   `json:"notes"`
}

const maxRequest = 64 << 10

var ops = []string{"list", "show", "status", "quality", "history", "config", "decide", "check", "undo", "tick"}

func handle(q request, log io.Writer) (any, error) {
	if !slices.Contains(ops, q.Op) {
		return nil, fail("invalid", "op must be one of %s", strings.Join(ops, ", "))
	}
	if q.Op == "config" {
		return loadConfig()
	}
	m, err := open(log)
	if err != nil {
		return nil, err
	}
	switch {
	case q.Op == "tick" && !m.c.mayTick():
		return nil, fail("forbidden", "only the human and gates.tick_actors run tick")
	case slices.Contains([]string{"decide", "check", "undo"}, q.Op) && !m.c.human():
		return nil, fail("forbidden", "only the human may %s", q.Op)
	}
	switch q.Op {
	case "tick":
		return m.tick()
	case "decide":
		return m.decide(q)
	case "check":
		return m.check(q.Job)
	case "undo":
		var back *Change
		err := m.s.update(func(d *doc) (err error) { back, err = d.undo(q.Change, m.c, time.Now().UTC()); return })
		if err != nil {
			return nil, err
		}
		m.tellChanges([]*Change{back})
		return map[string]any{"change": back}, nil
	}
	d, err := m.s.read()
	if err != nil {
		return nil, err
	}
	now := time.Now().UTC()
	switch q.Op {
	case "show":
		e := d.find(q.Job)
		if e == nil {
			return nil, fail("not_found", "no evaluation of job %d", q.Job)
		}
		return map[string]any{"evaluation": public(e)}, nil
	case "status":
		return m.status(d, now), nil
	case "quality":
		return map[string]any{"agents": m.quality(d, now)}, nil
	case "history":
		changes := slices.Clone(d.Changes)
		slices.Reverse(changes)
		return map[string]any{"changes": first(changes, q.Limit)}, nil
	}
	if q.Verdict != "" {
		if _, ok := worth[q.Verdict]; !ok {
			return nil, fail("invalid", "verdict must be pass, partial or failed")
		}
	}
	if q.State != "" && !slices.Contains([]string{Open, Judging, Settled}, q.State) {
		return nil, fail("invalid", "state must be open, judging or settled")
	}
	all := []brief{}
	for _, e := range slices.Backward(d.Evaluations) {
		if (q.State == "" || e.State == q.State) && (q.Verdict == "" || e.Verdict == q.Verdict) && (q.Agent == "" || e.Agent == q.Agent) {
			all = append(all, brief{e.Job, e.Agent, e.Title, e.RequestedBy, e.Finished, e.State, e.Verdict, e.By, e.Counts, len(e.Fixes)})
		}
	}
	return map[string]any{"evaluations": first(all, q.Limit), "total": len(all)}, nil
}

// brief is one evaluation in a list; show has the rest. A list of the longest
// evaluations in full would not fit into one answer.
type brief struct {
	Job         int64  `json:"job"`
	Agent       string `json:"agent"`
	Title       string `json:"title"`
	RequestedBy string `json:"requested_by"`
	Finished    string `json:"finished_at"`
	State       string `json:"state"`
	Verdict     string `json:"verdict,omitempty"`
	By          string `json:"by,omitempty"`
	Counts      bool   `json:"counts"`
	Fixes       int    `json:"fixes"`
}

func first[T any](all []T, limit int) []T {
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	if all == nil {
		return []T{}
	}
	return all[:min(limit, len(all))]
}

// public hides the ticket: it is between this module and the judge.
func public(e *Evaluation) *Evaluation {
	x := *e
	if x.Judge != nil {
		run := *x.Judge
		run.Ticket = ""
		x.Judge = &run
	}
	return &x
}

func (m *module) status(d *doc, now time.Time) map[string]any {
	counts := map[string]int{Open: 0, Judging: 0, Pass: 0, Partial: 0, Failed: 0}
	waiting := 0
	for _, e := range d.Evaluations {
		if e.State == Settled {
			counts[e.Verdict]++
			continue
		}
		counts[e.State]++
		if m.c.waits(e, now) {
			waiting++
		}
	}
	return map[string]any{"counts": counts, "last_tick": d.LastTick, "problem": d.Problem, "regulator": m.c.Regulator.Enabled, "judge": map[string]any{
		"enabled": m.c.Judge.Enabled, "agents": m.c.Judge.Agents, "used": d.usedToday(now), "per_day": m.c.Judge.PerDay, "waiting": waiting}}
}

type agentQuality struct {
	Agent string `json:"agent"`
	// Value is null until the regulator has enough evidence, and again when
	// none of its evidence lies in the window any more.
	Value   *float64  `json:"value"`
	At      time.Time `json:"at,omitzero"`
	Settled int       `json:"settled"`
	Judged  int       `json:"judged"`
	Open    int       `json:"open"`
	Missing string    `json:"missing,omitempty"`
}

func (m *module) quality(d *doc, now time.Time) []agentQuality {
	names := []string{}
	for _, e := range d.Evaluations {
		names = append(names, e.Agent)
	}
	for name := range d.Quality {
		names = append(names, name)
	}
	slices.Sort(names)
	all := []agentQuality{}
	for _, name := range slices.Compact(names) {
		x := d.estimate(m.c, name, now)
		a := agentQuality{Agent: name, Settled: x.settled, Judged: x.judged, Open: x.open, Missing: x.missing}
		if q := d.Quality[name]; q != nil && q.Value != nil && now.Sub(q.At) < time.Duration(m.c.Regulator.WindowDays)*day {
			a.Value, a.At, a.Missing = q.Value, q.At, ""
		}
		all = append(all, a)
	}
	return all
}

// decide is the human's verdict: it replaces any other and is evidence too.
func (m *module) decide(q request) (any, error) {
	if _, ok := worth[q.Verdict]; !ok {
		return nil, fail("invalid", "verdict must be pass, partial or failed")
	}
	fixes := []string{}
	for _, f := range q.Fixes {
		if f = m.c.line(f, 300); f != "" {
			fixes = append(fixes, f)
		}
	}
	if (q.Verdict == Partial) != (len(fixes) > 0) || len(fixes) > 20 {
		return nil, fail("invalid", "partial needs 1 to 20 fixes, pass and failed take none")
	}
	var e *Evaluation
	var changes []*Change
	judge := int64(0)
	if err := m.s.update(func(d *doc) error {
		if e = d.find(q.Job); e == nil {
			return fail("not_found", "no evaluation of job %d", q.Job)
		}
		if e.State == Judging && e.Judge != nil {
			judge, e.Judge = e.Judge.Job, nil
		}
		now := time.Now().UTC()
		d.settle(e, q.Verdict, "human", fixes, m.c.line(q.Notes, 1500), now)
		e.Counts = true
		changes = d.regulate(m.c, now)
		return nil
	}); err != nil {
		return nil, err
	}
	m.tell(e)
	m.tellChanges(changes)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	m.cancelJudge(ctx, judge)
	return map[string]any{"evaluation": public(e)}, nil
}

// check lets the sensors look at a job again, or at an old one for the first time.
func (m *module) check(id int64) (any, error) {
	if id < 1 {
		return nil, fail("invalid", "check needs a job id")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
	defer cancel()
	j, output, readable, err := m.read(ctx, id)
	if err != nil {
		return nil, err
	}
	if !j.finished() {
		return nil, fail("conflict", "job %d is %s: only done and failed jobs are evaluated", id, j.State)
	}
	if j.RequestedBy == me {
		return nil, fail("conflict", "job %d is a judge's own run", id)
	}
	e := m.evaluate(ctx, j, output, readable, time.Now().UTC())
	if err := m.s.update(func(d *doc) error {
		if old := d.find(id); old != nil {
			if old.State == Judging {
				return fail("conflict", "job %d is being judged", id)
			}
			e.Previous = old.Previous
			if old.Verdict != "" {
				e.Previous = append(e.Previous, Past{old.Verdict, old.By, old.SettledAt})
			}
		}
		d.add(e, m.c.Keep.Evaluations, time.Now().UTC())
		return nil
	}); err != nil {
		return nil, err
	}
	m.tell(e)
	return map[string]any{"evaluation": public(e)}, nil
}

func document(op string, data any, err error) ([]byte, int) {
	out := map[string]any{"ok": err == nil, "op": op}
	code := 0
	if err != nil {
		out["error"] = map[string]string{"code": codeOf(err), "message": printable(err.Error())}
		code = exitCodes[codeOf(err)]
	} else {
		out["data"] = data
	}
	var b strings.Builder
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(out)
	return []byte(b.String()), code
}

// API answers one JSON request with one JSON document.
func API(in io.Reader, out, errOut io.Writer) int {
	var q request
	raw, err := io.ReadAll(io.LimitReader(in, maxRequest))
	if err == nil && json.Unmarshal(raw, &q) != nil {
		err = fail("invalid", "the api entrypoint reads one JSON request on stdin, for example {\"op\":\"list\"}")
	}
	var data any
	if err == nil {
		data, err = handle(q, errOut)
	}
	doc, code := document(q.Op, data, err)
	_, _ = out.Write(doc)
	return code
}

const help = `evaluations — judges finished jobs: sensors first, then a judge without tools, then a quality per agent

  list [--state S] [--verdict V] [--agent A] [--limit N]   evaluations, newest first
  show JOB                 one evaluation with its facts, fixes and earlier verdicts
  status                   counts, the judge's budget, the last tick
  quality                  the quality of each agent, or what is missing for one
  history [--limit N]      what the regulator changed, with its evidence
  decide JOB pass|failed|partial [--fix TEXT]... [--notes TEXT]   your own verdict (human only)
  check JOB                let the sensors look at a job again, or at an old one (human only)
  undo CHANGE              take back a change of the regulator (human only)
  tick                     one round by hand: new jobs, the judge, the regulator
  config                   the merged config as JSON

  --json before the command prints the api entrypoint's JSON document.
  States: open, judging, settled. Verdicts: pass, partial, failed.
  Exit codes: 0 ok, 1 internal, 2 invalid, 3 not found, 4 conflict, 5 config, 7 forbidden.
`

// CLI turns VERB ARGS into a request and prints its answer.
func CLI(args []string, out, errOut io.Writer) int {
	asJSON := len(args) > 0 && args[0] == "--json"
	if asJSON {
		args = args[1:]
	}
	if len(args) == 0 || args[0] == "help" || args[0] == "--help" || args[0] == "-h" {
		fmt.Fprint(out, help)
		return 0
	}
	q, err := parse(args)
	var data any
	if err == nil {
		data, err = handle(q, errOut)
	}
	doc, code := document(q.Op, data, err)
	switch {
	case asJSON:
		_, _ = out.Write(doc)
	case err != nil:
		fmt.Fprintln(errOut, "evaluations:", printable(err.Error()))
	case q.Op == "config":
		raw, _ := json.Marshal(data)
		fmt.Fprintln(out, string(raw))
	default:
		show(out, q.Op, data)
	}
	return code
}

func parse(args []string) (request, error) {
	q := request{Op: args[0]}
	words := map[string]int{"list": 0, "status": 0, "quality": 0, "history": 0, "tick": 0, "config": 0, "show": 1, "check": 1, "undo": 1, "decide": 2}
	flags := map[string][]string{"list": {"--state", "--verdict", "--agent", "--limit"}, "history": {"--limit"}, "decide": {"--fix", "--notes"}}
	n, known := words[q.Op]
	if !known {
		return q, fail("invalid", "unknown command %q; see help", args[0])
	}
	var got []string
	for i := 1; i < len(args); i++ {
		if !slices.Contains(flags[q.Op], args[i]) {
			got = append(got, args[i])
			continue
		}
		if i+1 == len(args) {
			return q, fail("invalid", "%s needs a value", args[i])
		}
		v := args[i+1]
		switch args[i] {
		case "--state":
			q.State = v
		case "--verdict":
			q.Verdict = v
		case "--agent":
			q.Agent = v
		case "--fix":
			q.Fixes = append(q.Fixes, v)
		case "--notes":
			q.Notes = v
		case "--limit":
			limit, err := strconv.Atoi(v)
			if err != nil || limit < 1 || limit > 500 {
				return q, fail("invalid", "--limit must be 1 to 500")
			}
			q.Limit = limit
		}
		i++
	}
	if len(got) != n {
		return q, fail("invalid", "%s takes %d argument(s); see help", q.Op, n)
	}
	if n > 0 {
		id, err := strconv.ParseInt(got[0], 10, 64)
		if err != nil || id < 1 {
			return q, fail("invalid", "%q is not a number", got[0])
		}
		if q.Op == "undo" {
			q.Change = id
		} else {
			q.Job = id
		}
	}
	if n > 1 {
		q.Verdict = got[1]
	}
	return q, nil
}

func show(out io.Writer, op string, data any) {
	d, _ := data.(map[string]any)
	switch op {
	case "list":
		all := d["evaluations"].([]brief)
		if len(all) == 0 {
			fmt.Fprintln(out, "no evaluations")
		}
		for _, e := range all {
			verdict := e.State
			if e.State == Settled {
				verdict = e.Verdict + " by " + e.By
			}
			fmt.Fprintf(out, "%-6d %-19s %-16s %s\n", e.Job, verdict, e.Agent, e.Title)
		}
	case "quality":
		for _, a := range d["agents"].([]agentQuality) {
			fmt.Fprintf(out, "%-20s %-5s settled by sensors %d, judged %d, open %d", a.Agent, number(a.Value), a.Settled, a.Judged, a.Open)
			if a.Missing != "" {
				fmt.Fprint(out, "; needs ", a.Missing)
			}
			fmt.Fprintln(out)
		}
	case "history":
		for _, ch := range d["changes"].([]*Change) {
			mark := ""
			if ch.Undone {
				mark = " (undone)"
			}
			fmt.Fprintf(out, "%-4d %s %s: %s -> %s%s; %s\n", ch.ID, ch.At.Format(time.RFC3339), ch.Agent, number(ch.From), number(ch.To), mark, ch.Why)
		}
	case "show", "decide", "check":
		e := d["evaluation"].(*Evaluation)
		fmt.Fprintf(out, "job %d of %s: %s %s\n%s\n", e.Job, e.Agent, e.State, e.Verdict, e.Title)
		for _, f := range e.Facts {
			fmt.Fprintf(out, "  [%s] %s\n", f.Level, f.Text)
		}
		for _, f := range e.Fixes {
			fmt.Fprintln(out, "  fix:", f)
		}
		if e.State == Open {
			fmt.Fprintln(out, "  question:", e.Question)
		}
		for _, l := range []string{e.Notes, e.Waiting} {
			if l != "" {
				fmt.Fprintln(out, "  "+l)
			}
		}
	default:
		raw, _ := json.MarshalIndent(d, "", "  ")
		fmt.Fprintln(out, string(raw))
	}
}
