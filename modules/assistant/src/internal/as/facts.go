package as

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

type row map[string]any

// section is one list of the state; items stand in order of importance, so that the last ones go first.
type section struct {
	name  string
	items []row
	gone  int // left out for room
}

// facts is what Kombinat looks like right now, bounded and masked.
type facts struct {
	mu      sync.Mutex
	lists   []*section
	info    row
	missing []string
	offered []string // the kinds of actions that would work here now
	looks   []string // what can be looked up here now
}

func (f *facts) add(name string, items []row) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(items) > 0 {
		f.lists = append(f.lists, &section{name: name, items: items})
	}
}

func (f *facts) set(k string, v any) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.info[k] = v
}

func (f *facts) miss(what string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.missing = append(f.missing, what)
}

// put sets a value that is not empty.
func (r row) put(k string, v any) row {
	switch x := v.(type) {
	case string:
		if x == "" {
			return r
		}
	case int64:
		if x == 0 {
			return r
		}
	}
	r[k] = v
	return r
}

type job struct {
	ID          int64  `json:"id"`
	Agent       string `json:"agent"`
	Tier        string `json:"tier"`
	Task        int64  `json:"task"`
	Title       string `json:"title"`
	State       string `json:"state"`
	RequestedBy string `json:"requested_by"`
	Approval    int64  `json:"approval"`
	Error       string `json:"error"`
	Finished    string `json:"finished_at"`
}

// jobTitle starts the title of every job of this module, so that it finds its own and never shows them to the model.
const jobTitle = "assistant turn "

type agent struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	Tier        string `json:"tier"`
	Access      string `json:"access"`
	Pool        string `json:"pool"`
	Found       bool   `json:"found"`
	Missing     string `json:"missing"`
	Shares      *bool  `json:"shares_prompts"`
	// How a live one is started.
	Driver  string   `json:"driver"`
	Model   string   `json:"model"`
	Effort  string   `json:"effort"`
	Models  []string `json:"models"`
	Efforts []string `json:"efforts"`
	PassEnv []string `json:"pass_env"`
}

// lookAccess is the fleet's access of an agent with reading tools: the web or listed folders. It changes nothing,
// but it is no agent without tools.
const lookAccess = "look"

// private reports a stated promise that the agent's prompts stay with its own provider.
func (a agent) private() bool { return a.Shares != nil && !*a.Shares }

type pool struct {
	Pool   string   `json:"pool"`
	Agents []string `json:"agents"`
	State  string   `json:"state"`
	Why    string   `json:"why"`
	// What the fleet knows of the end of a limit.
	Cooldown *time.Time `json:"cooldown_until"`
	Usage    []struct {
		Blocks bool       `json:"blocks"`
		Resets *time.Time `json:"resets_at"`
	} `json:"usage"`
}

type task struct {
	ID       int64          `json:"id"`
	Title    string         `json:"title"`
	Status   string         `json:"status"`
	Priority int64          `json:"priority"`
	Owner    string         `json:"owner"`
	Body     map[string]any `json:"body"`
}

type proposal struct {
	ID        int64  `json:"id"`
	Title     string `json:"title"`
	Summary   string `json:"summary"`
	FirstStep string `json:"first_step"`
	Category  string `json:"category"`
	Effort    string `json:"effort"`
	Impact    int64  `json:"impact"`
	Hint      string `json:"agent_hint"`
	Project   string `json:"project"`
	Status    string `json:"status"`
}

type slot struct {
	ID       int64  `json:"id"`
	Proposal int64  `json:"proposal"`
	Title    string `json:"title"`
	Status   string `json:"status"`
	At       string `json:"scheduled_at"`
	Reason   string `json:"reason"`
	Job      int64  `json:"job"`
}

type wfRun struct {
	ID     int64  `json:"id"`
	Title  string `json:"title"`
	Status string `json:"status"`
	Done   int64  `json:"done"`
	Total  int64  `json:"total"`
	Error  string `json:"error"`
	Waits  []struct {
		What string `json:"what"`
		Step string `json:"step"`
	} `json:"waits"`
}

// desk is the engine's hands: it reads other modules and does what was confirmed.
type desk struct {
	cfg Config
	bus *bus
	on  []string // modules that run now
	// remote: the sentence came through an actor of remote.actors, so only the lists of remote.* are read.
	remote bool

	meterOnce sync.Once
	pools     []pool
	poolsErr  error
}

// meter is the fleet's allowance meter, asked once for a sentence.
func (d *desk) meter(ctx context.Context) ([]pool, error) {
	d.meterOnce.Do(func() {
		var doc struct {
			Pools []pool `json:"pools"`
		}
		d.poolsErr = d.bus.cli(ctx, &doc, d.cfg.Modules.Fleet, "", "meter")
		d.pools = doc.Pools
	})
	return d.pools, d.poolsErr
}

func (d *desk) has(module string) bool { return module != "" && slices.Contains(d.on, module) }

// opens asks a module whether its own gate lets this module decide there. The gate
// itself decides again when the action runs; this only keeps hopeless proposals away.
func (d *desk) opens(ctx context.Context, module string) bool {
	var c struct {
		Gates struct {
			Human []string `json:"human_actors"`
		} `json:"gates"`
	}
	var err error
	if module == d.cfg.Modules.Workflows {
		err = d.bus.api(ctx, &c, module, map[string]any{"op": "config"})
	} else {
		err = d.bus.cli(ctx, &c, module, "", "config")
	}
	return err == nil && slices.Contains(c.Gates.Human, self)
}

func iso(s string) string {
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		return ""
	}
	return t.Local().Format("2006-01-02 15:04")
}

var numberRe = regexp.MustCompile(`\b[1-9]\d{0,8}\b`)

// gather reads the state. Every module is asked at the same time; one that does not answer is named as missing.
func (d *desk) gather(ctx context.Context, sentence string) *facts {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	c, m := &d.cfg, d.cfg.Modules
	f := &facts{info: row{"now": time.Now().Format("2006-01-02 15:04 Monday")}}
	var off []string
	var err error
	if d.on, off, err = d.bus.running(ctx); err != nil {
		f.miss("modules")
	}
	f.set("modules_running", strings.Join(d.on, " "))
	f.set("modules_off", strings.Join(off, " "))

	open := map[string]bool{}
	var mu sync.Mutex
	var wg sync.WaitGroup
	ask := func(module, name, what string, fn func() error) {
		if module == "" || !d.sees(name) {
			return
		}
		if !d.has(module) {
			f.miss(what + ": the module " + module + " is off")
			return
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := fn(); err != nil {
				f.miss(what + ": " + c.line(err.Error(), 150))
			}
		}()
	}
	gate := func(module string, prefix string) {
		if d.has(module) && slices.ContainsFunc(c.Actions.Allow, func(k string) bool { return strings.HasPrefix(k, prefix) }) {
			wg.Add(1)
			go func() {
				defer wg.Done()
				ok := d.opens(ctx, module)
				mu.Lock()
				open[module] = ok
				mu.Unlock()
			}()
		}
	}

	ask(m.Tasks, "tasks", "tasks", func() error {
		var doc struct {
			Tasks []task `json:"tasks"`
		}
		if err := d.bus.api(ctx, &doc, m.Tasks, map[string]any{"op": "list", "limit": 200}); err != nil {
			return err
		}
		order := []string{"running", "failed", "queued", "planned", "idea", "done", "dropped"}
		slices.SortStableFunc(doc.Tasks, func(a, b task) int { return slices.Index(order, a.Status) - slices.Index(order, b.Status) })
		counts := map[string]int{}
		var rows []row
		for _, t := range doc.Tasks {
			if counts[t.Status]++; len(rows) < 60 && (counts[t.Status] <= 5 || !slices.Contains([]string{"done", "dropped"}, t.Status)) {
				rows = append(rows, row{"id": t.ID, "status": t.Status, "title": c.line(t.Title, 160)}.put("priority", t.Priority).put("owner", c.line(t.Owner, 64)))
			}
		}
		f.set("task_counts", counts)
		f.add("tasks", rows)
		return nil
	})
	ask(m.Worker, "jobs", "jobs", func() error {
		var jobs []job
		if err := d.bus.cli(ctx, &jobs, m.Worker, "", "list", "--limit", "60"); err != nil {
			return err
		}
		var rows []row
		for pass := range 2 { // what still goes on first
			for _, j := range jobs {
				active := slices.Contains([]string{"pending_approval", "queued", "running"}, j.State)
				if active != (pass == 0) || strings.HasPrefix(j.Title, jobTitle) || len(rows) >= 25 {
					continue
				}
				rows = append(rows, row{"id": j.ID, "state": j.State, "agent": c.line(j.Agent, 64), "title": c.line(j.Title, 120)}.
					put("task", j.Task).put("approval", j.Approval).put("error", c.line(j.Error, 160)).put("finished", iso(j.Finished)))
			}
		}
		f.add("jobs", rows)
		return nil
	})
	ask(m.Approvals, "requests", "requests waiting for the human's stamp", func() error {
		var doc struct {
			Requests []struct {
				ID        int64  `json:"id"`
				Tier      string `json:"tier"`
				Title     string `json:"title"`
				Requester string `json:"requester"`
			} `json:"requests"`
		}
		if err := d.bus.api(ctx, &doc, m.Approvals, map[string]any{"op": "list", "state": "pending", "limit": 20}); err != nil {
			return err
		}
		var rows []row
		for _, r := range doc.Requests {
			rows = append(rows, row{"id": r.ID, "tier": r.Tier, "title": c.line(r.Title, 160), "from": c.line(r.Requester, 64)})
		}
		f.set("requests_waiting", len(rows))
		f.add("requests", rows)
		return nil
	})
	ask(m.Proposals, "proposals", "proposals", func() error {
		var list []proposal
		if err := d.bus.cli(ctx, &list, m.Proposals, "", "list", "--limit", "20"); err != nil {
			return err
		}
		var rows []row
		for _, p := range list {
			rows = append(rows, row{"id": p.ID, "status": p.Status, "title": c.line(p.Title, 140), "summary": c.line(p.Summary, 160), "effort": p.Effort, "impact": p.Impact})
		}
		f.add("proposals", rows)
		return nil
	})
	ask(m.Schedule, "schedule", "schedule", func() error {
		var st struct {
			Mode    string `json:"mode"`
			Gate    string `json:"gate"`
			NextDue string `json:"next_due"`
		}
		if err := d.bus.cli(ctx, &st, m.Schedule, "", "status"); err != nil {
			return err
		}
		f.set("schedule", row{"mode": st.Mode, "sends": c.line(st.Gate, 200)}.put("next", iso(st.NextDue)))
		var slots []slot
		if err := d.bus.cli(ctx, &slots, m.Schedule, "", "list", "--limit", "20"); err != nil {
			return err
		}
		var rows []row
		for _, s := range slots {
			rows = append(rows, row{"id": s.ID, "status": s.Status, "title": c.line(s.Title, 140)}.put("at", iso(s.At)).put("reason", c.line(s.Reason, 120)).put("job", s.Job))
		}
		f.add("schedule_slots", rows)
		return nil
	})
	ask(m.Workflows, "workflows", "workflows", func() error {
		var doc struct {
			Runs []wfRun `json:"runs"`
		}
		if err := d.bus.api(ctx, &doc, m.Workflows, map[string]any{"op": "list"}); err != nil {
			return err
		}
		var rows []row
		for _, r := range doc.Runs[:min(len(doc.Runs), 12)] {
			var waits []string
			for _, w := range r.Waits {
				waits = append(waits, c.line(w.What+" "+w.Step, 60))
			}
			rows = append(rows, row{"id": r.ID, "status": r.Status, "title": c.line(r.Title, 120), "steps": fmt.Sprintf("%d of %d", r.Done, r.Total)}.
				put("waits_for_the_human", strings.Join(waits, ", ")).put("error", c.line(r.Error, 160)))
		}
		f.add("workflows", rows)
		return nil
	})
	ask(m.Fleet, "agents", "agents", func() error {
		var doc struct {
			Agents []agent `json:"agents"`
		}
		if err := d.bus.cli(ctx, &doc, m.Fleet, "", "agents"); err != nil {
			return err
		}
		var rows []row
		for _, a := range doc.Agents[:min(len(doc.Agents), 25)] {
			can := "answers in words only"
			if a.Tier != "read" || a.Access == "full" {
				can = "may change files"
			} else if a.Access == lookAccess {
				can = "reads the web or folders the human listed, changes nothing"
			}
			rows = append(rows, row{"name": c.line(a.Name, 64), "can": can, "about": c.line(a.Description, 100)})
		}
		f.add("agents", rows)
		return nil
	})
	ask(m.Fleet, "limits", "limits", func() error {
		pools, err := d.meter(ctx)
		if err != nil {
			return err
		}
		var rows []row
		for _, p := range pools[:min(len(pools), 15)] {
			rows = append(rows, row{"pool": c.line(p.Pool, 64), "state": p.State, "agents": c.line(strings.Join(p.Agents, " "), 200)}.put("why", c.line(p.Why, 160)))
		}
		f.add("limits", rows)
		return nil
	})
	if d.has(m.Sessions) { // a machine without it is not worth a word
		ask(m.Sessions, "conversations", "conversations with coding agents", func() error {
			rows, err := d.sessionRows(ctx, "list", "", 12)
			f.add("open_conversations", rows)
			return err
		})
	}
	gate(m.Proposals, "proposal.")
	gate(m.Schedule, "schedule.")
	gate(m.Workflows, "workflow.")
	if d.sees("mentioned") {
		wg.Add(1)
		go func() { defer wg.Done(); d.mentioned(ctx, f, sentence) }()
	}
	wg.Wait()
	if d.remote {
		f.withhold()
	}

	for _, k := range kindNames() {
		mod := kinds[k].module(c)
		if slices.Contains(c.Actions.Allow, k) && d.has(mod) && (!kinds[k].gated || open[mod]) {
			f.offered = append(f.offered, k)
		}
	}
	f.looks = d.readable()
	slices.Sort(f.missing)
	return f
}

// mentioned looks closer at the tasks and jobs whose numbers the human said, so that
// "what came of 12" has an answer without giving the model a way to ask.
func (d *desk) mentioned(ctx context.Context, f *facts, sentence string) {
	c, m := &d.cfg, d.cfg.Modules
	var rows []row
	seen := map[string]bool{}
	for _, n := range numberRe.FindAllString(sentence, 12) {
		if seen[n] || len(seen) == 3 {
			continue
		}
		seen[n] = true
		id, _ := strconv.ParseInt(n, 10, 64)
		if d.has(m.Tasks) {
			if t, err := d.task(ctx, id); err == nil {
				rows = append(rows, row{"task": id, "status": t.Status, "title": c.line(t.Title, 200)}.put("text", c.text(t.order(), 900)))
			}
		}
		if !d.has(m.Worker) {
			continue
		}
		var j job
		if d.bus.cli(ctx, &j, m.Worker, "", "show", n) != nil || strings.HasPrefix(j.Title, jobTitle) {
			continue
		}
		r := row{"job": id, "state": j.State, "agent": c.line(j.Agent, 64), "title": c.line(j.Title, 200)}.put("task", j.Task).put("error", c.line(j.Error, 300))
		var out struct {
			Output string `json:"output"`
		}
		if j.State == "done" && d.bus.cli(ctx, &out, m.Worker, "", "output", n) == nil {
			r.put("answer", c.text(out.Output, 1500))
		}
		rows = append(rows, r)
	}
	f.add("mentioned", rows)
}

func (d *desk) task(ctx context.Context, id int64) (task, error) {
	var doc struct {
		Task task `json:"task"`
	}
	err := d.bus.api(ctx, &doc, d.cfg.Modules.Tasks, map[string]any{"op": "show", "id": id})
	return doc.Task, err
}

// order is the work order of a task as the worker reads it.
func (t task) order() string {
	for _, k := range []string{"prompt", "summary"} {
		if s, ok := t.Body[k].(string); ok && strings.TrimSpace(s) != "" {
			return s
		}
	}
	return ""
}

// prompt is the text an agent gets for the task, the same the worker makes of it.
func (t task) prompt() string {
	if s, ok := t.Body["prompt"].(string); ok && strings.TrimSpace(s) != "" {
		return s
	}
	s := "You are an agent in the Kombinat system. Do the task below and answer concisely, in the language of the task.\n\n# Task\n" + t.Title + "\n"
	if o := t.order(); o != "" {
		s += "\n# Description\n" + o + "\n"
	}
	return s
}

func jsonOf(v any) string {
	raw, err := json.Marshal(v) // escapes < and >, so no text can close a frame
	if err != nil {
		return "null"
	}
	return string(raw)
}

// render is the state as JSON of at most max bytes; what does not fit is counted.
func (f *facts) render(max int) (string, error) {
	for {
		doc, gone := row{}, map[string]int{}
		for k, v := range f.info {
			doc[k] = v
		}
		var big *section
		size := 0
		for _, s := range f.lists {
			doc[s.name] = s.items
			if s.gone > 0 {
				gone[s.name] = s.gone
			}
			// What the human asked about by number goes last.
			n := len(jsonOf(s.items))
			if s.name == "mentioned" {
				n /= 4
			}
			if len(s.items) > 0 && n > size {
				big, size = s, n
			}
		}
		if len(gone) > 0 {
			doc["left_out_for_room"] = gone
		}
		if len(f.missing) > 0 {
			doc["not_known"] = f.missing
		}
		out := jsonOf(doc)
		if len(out) <= max {
			return out, nil
		}
		if big == nil {
			return "", errors.New("the state does not fit into the prompt")
		}
		cut := (len(big.items) + 3) / 4
		big.items, big.gone = big.items[:len(big.items)-cut], big.gone+cut
	}
}
