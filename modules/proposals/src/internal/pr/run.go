package pr

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	mrand "math/rand/v2"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Proposer is the ProposedBy of every proposal an agent's answer brought.
const Proposer = "proposer"

const maxFocus = 300

func token() string {
	b := make([]byte, 12)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func (m *Module) rng() *mrand.Rand {
	seed := uint64(m.Cfg.Proposer.Seed)
	if seed == 0 {
		seed = uint64(time.Now().UnixNano())
	}
	return mrand.New(mrand.NewPCG(seed, seed^0x9e3779b97f4a7c15))
}

// mayRun reports whether this actor may start a proposer run.
func (m *Module) mayRun() error {
	if m.Human || slices.Contains(m.Cfg.Gates.RunActors, m.Actor) {
		return nil
	}
	return fail(exitDenied, "%q may not start the proposer: it is for the actors of gates.run_actors", m.Actor)
}

// agentInfo is what the fleet says about an agent.
type agentInfo struct {
	Name    string `json:"name"`
	Tier    string `json:"tier"`
	Found   *bool  `json:"found"`
	Missing string `json:"missing"`
}

// checkAgent asks the fleet for the agent's tier before any data is packed
// and returns it; "" when modules.fleet is off.
func (m *Module) checkAgent(agent string) (string, error) {
	f := m.Cfg.Modules.Fleet
	if f == "" {
		return "", nil
	}
	var a agentInfo
	if err := m.Bus.CallJSON(f, &a, "show", agent); err != nil {
		var re *RunError
		if errors.As(err, &re) && re.Code == exitNotFound {
			return "", fail(exitNotFound, "agent %s: the fleet does not know it", agent)
		}
		return "", fail(exitConfig, "agent %s: cannot ask the fleet (%s) for its tier: %v", agent, f, err)
	}
	if a.Found != nil && !*a.Found {
		return "", fail(exitConfig, "agent %s cannot run here: %s", agent, dash(a.Missing))
	}
	if !slices.Contains(m.Cfg.Gates.AgentTiers, a.Tier) {
		return "", fail(exitDenied, "agent %s is tier %q; gates.agent_tiers allows %s (the pack holds private data and a stamp would copy it into the log)",
			agent, a.Tier, strings.Join(m.Cfg.Gates.AgentTiers, ", "))
	}
	return a.Tier, nil
}

// workerConf is what the proposer needs of the worker's config.
type workerConf struct {
	Queue struct {
		PromptMaxBytes int `json:"prompt_max_bytes"`
	} `json:"queue"`
	Gate struct {
		Tiers []string `json:"tiers"`
	} `json:"gate"`
}

// workerConfig reads the worker's config; ok is false when it cannot.
func (m *Module) workerConfig() (workerConf, bool) {
	var cfg workerConf
	if err := m.Bus.CallJSON(m.Cfg.Modules.Worker, &cfg, "config"); err != nil {
		return cfg, false
	}
	return cfg, true
}

// workerLimit is the worker's prompt cap, or 0 when it cannot be read.
func (m *Module) workerLimit() int {
	cfg, _ := m.workerConfig()
	return cfg.Queue.PromptMaxBytes
}

// jobInfo is what the worker says about a job.
type jobInfo struct {
	ID        int64  `json:"id"`
	Agent     string `json:"agent"`
	Tier      string `json:"tier"`
	State     string `json:"state"`
	Error     string `json:"error"`
	Truncated bool   `json:"output_truncated"`
}

// ProposeOpts are the knobs of one run.
type ProposeOpts struct {
	Count int
	Focus string
	Agent string
}

// Propose starts one proposer run: it takes the single run slot, packs the
// sources and queues the pack for the agent at the worker.
func (m *Module) Propose(o ProposeOpts) (*Run, error) {
	if err := m.mayRun(); err != nil {
		return nil, err
	}
	if !m.Bus.Has() {
		return nil, fail(exitConfig, "the proposer needs the module bus: run through kombinat with modules.grants = [\"proposals:*\"]")
	}
	if o.Count == 0 {
		o.Count = m.Cfg.Proposer.Count
	}
	if o.Count < 1 || o.Count > 20 {
		return nil, fail(exitUsage, "--count must be 1–20")
	}
	if o.Agent == "" {
		o.Agent = m.Cfg.Proposer.Agent
	}
	if !nameRe.MatchString(o.Agent) {
		return nil, fail(exitUsage, "agent %q is not a kebab-case name", o.Agent)
	}
	focus, err := text("focus", o.Focus, maxFocus, false)
	if err != nil {
		return nil, fail(exitUsage, "%v", err)
	}
	tier, err := m.checkAgent(o.Agent)
	if err != nil {
		return nil, err
	}
	wc, wok := m.workerConfig()
	if tier != "" && wok && slices.Contains(wc.Gate.Tiers, tier) {
		return nil, fail(exitDenied, "the worker stamps tier %q (its gate.tiers): the approval would copy the pack into the log; pick an agent of an ungated tier", tier)
	}
	rng := m.rng()
	lenses := drawLenses(m.Cfg.LensesList, m.Cfg.Proposer.Lenses, rng)
	claim := token()
	var r *Run
	var stale []*Run
	var fb section
	err = m.Store.Update(func(d *storeDoc) (bool, error) {
		stale = m.expire(d)
		if a := d.activeRun(); a != nil {
			// An expired run is no longer active, so stale is empty here.
			return false, fail(exitConflict, "run %d is still %s (job %d): one run at a time", a.ID, a.Status, a.Job)
		}
		r = &Run{ID: d.NextRun, Status: RunCollecting, RequestedBy: m.Actor, Agent: o.Agent, Count: o.Count, Focus: focus, Lenses: lenses, Claim: claim, Created: now()}
		d.NextRun++
		d.Runs = append(d.Runs, r)
		d.record(m.Actor, "run", 0, r.ID, map[string]any{"agent": o.Agent, "count": o.Count, "focus": focus})
		d.trim(m.Cfg.Keep.Runs, m.Cfg.Keep.History)
		// The feedback comes from this same state; the slow sources are read
		// after the lock is released, while the run holds the slot as collecting.
		fb = m.feedback(d)
		return true, nil
	})
	m.emitExpired(stale)
	if err != nil {
		return nil, err
	}
	limit := m.Cfg.Pack.MaxBytes
	if w := wc.Queue.PromptMaxBytes; w > 0 && w < limit {
		limit = w
	}
	pack := m.Build(fb, o.Count, focus, lenses, rng, limit)
	sum := sha256.Sum256([]byte(pack.Prompt))
	var err2 error
	if len(pack.Prompt) > limit {
		err2 = fmt.Errorf("the instructions alone take %d bytes, over the cap of %d: raise pack.max_bytes and the worker's queue.prompt_max_bytes, or shorten categories and lenses", len(pack.Prompt), limit)
	}
	args := []string{"--json", "enqueue", o.Agent, "--stdin", "--title", fmt.Sprintf("proposals run %d", r.ID)}
	if m.Cfg.Proposer.Model != "" {
		args = append(args, "--model", m.Cfg.Proposer.Model)
	}
	if m.Cfg.Proposer.Effort != "" {
		args = append(args, "--effort", m.Cfg.Proposer.Effort)
	}
	var job jobInfo
	var out string
	if err = err2; err == nil {
		out, err = m.Bus.RunCLI(m.Cfg.Modules.Worker, args, pack.Prompt)
	}
	if err == nil {
		if jerr := json.Unmarshal([]byte(out), &job); jerr != nil || job.ID == 0 {
			err = fmt.Errorf("the worker's answer to enqueue holds no job")
		}
	}
	if err == nil && !slices.Contains(m.Cfg.Gates.AgentTiers, job.Tier) {
		_, _ = m.Bus.RunCLI(m.Cfg.Modules.Worker, []string{"cancel", strconv.FormatInt(job.ID, 10), "--reason", "proposals: tier not in gates.agent_tiers"}, "")
		err = fmt.Errorf("the worker queued agent %s at tier %q, which gates.agent_tiers does not allow; job %d cancelled", o.Agent, job.Tier, job.ID)
	}
	ok := false
	uerr := m.Store.Update(func(d *storeDoc) (bool, error) {
		x := d.run(r.ID)
		if x == nil || x.Status != RunCollecting || x.Claim != claim {
			return false, nil
		}
		x.Claim, x.PackBytes, x.PackSHA, x.Manifest, x.Projects = "", len(pack.Prompt), hex.EncodeToString(sum[:]), pack.Manifest, pack.Projects
		if err != nil {
			x.Status, x.Finished, x.Error = RunFailed, now(), short(err.Error(), 500)
			d.record(m.Actor, "run.failed", 0, x.ID, map[string]any{"error": x.Error})
		} else {
			x.Status, x.Job, x.JobState = RunThinking, job.ID, job.State
			ok = true
		}
		r = x
		return true, nil
	})
	if uerr != nil {
		return nil, uerr
	}
	if err != nil {
		m.emit(event{"run.failed", runSubj(r.ID), fmt.Sprintf("proposer run %d failed: %s", r.ID, short(r.Error, 120)),
			map[string]any{"run": r.ID, "agent": r.Agent, "error": r.Error}})
		return r, fail(exitInternal, "run %d failed: %v", r.ID, err)
	}
	if !ok {
		// The run went stale and failed while the pack was built: take the job back.
		_, _ = m.Bus.RunCLI(m.Cfg.Modules.Worker, []string{"cancel", strconv.FormatInt(job.ID, 10), "--reason", "proposals: run expired"}, "")
		return r, fail(exitConflict, "run %d expired while its pack was built; job %d cancelled", r.ID, job.ID)
	}
	m.emit(event{"run.started", runSubj(r.ID), fmt.Sprintf("proposer run %d: %d proposals from %s (job %d)", r.ID, r.Count, r.Agent, r.Job),
		map[string]any{"run": r.ID, "agent": r.Agent, "count": r.Count, "focus": r.Focus, "job": r.Job, "job_state": r.JobState,
			"pack_bytes": r.PackBytes, "pack_sha256": r.PackSHA, "requested_by": r.RequestedBy}})
	return r, nil
}

func runSubj(id int64) string { return fmt.Sprintf("run/%d", id) }

// expire fails collecting runs older than proposer.stale_minutes: their
// collector died or hangs.
func (m *Module) expire(d *storeDoc) []*Run {
	var out []*Run
	limit := time.Duration(m.Cfg.Proposer.StaleMinutes) * time.Minute
	for _, r := range d.Runs {
		if r.Status != RunCollecting {
			continue
		}
		t, err := time.Parse(time.RFC3339, r.Created)
		if err == nil && time.Since(t) < limit {
			continue
		}
		r.Status, r.Finished, r.Claim = RunFailed, now(), ""
		r.Error = fmt.Sprintf("the pack was not queued within %d minutes", m.Cfg.Proposer.StaleMinutes)
		d.record(m.Actor, "run.failed", 0, r.ID, map[string]any{"error": r.Error})
		out = append(out, r)
	}
	return out
}

func (m *Module) emitExpired(runs []*Run) {
	for _, r := range runs {
		m.emit(event{"run.failed", runSubj(r.ID), fmt.Sprintf("proposer run %d failed: %s", r.ID, r.Error),
			map[string]any{"run": r.ID, "agent": r.Agent, "error": r.Error}})
	}
}

// SyncResult says what one sync changed.
type SyncResult struct {
	Checked  int      `json:"checked"`
	Finished []int64  `json:"finished"`
	Errors   []string `json:"errors,omitempty"`
}

// Sync asks the worker about every thinking run and reads finished answers.
// Each answer is parsed at most once: the run is checked again under the lock.
func (m *Module) Sync() (SyncResult, error) {
	var res SyncResult
	var runs []Run
	var stale []*Run
	err := m.Store.Update(func(d *storeDoc) (bool, error) {
		stale = m.expire(d)
		for _, r := range d.Runs {
			if r.Status == RunThinking {
				runs = append(runs, *r)
			}
		}
		return len(stale) > 0, nil
	})
	m.emitExpired(stale)
	if err != nil {
		return res, err
	}
	if len(runs) == 0 {
		return res, nil
	}
	if !m.Bus.Has() {
		return res, fail(exitConfig, "reading the worker needs the module bus")
	}
	for _, r := range runs {
		res.Checked++
		var job jobInfo
		err := m.Bus.CallJSON(m.Cfg.Modules.Worker, &job, "show", strconv.FormatInt(r.Job, 10))
		var re *RunError
		switch {
		case errors.As(err, &re) && re.Code == exitNotFound:
			job.State, job.Error = "failed", "the worker no longer has the job"
		case err != nil:
			res.Errors = append(res.Errors, fmt.Sprintf("run %d: %v", r.ID, err))
			continue
		}
		var answer string
		var failure string
		switch job.State {
		case "pending_approval", "queued", "running":
			if job.State != r.JobState {
				_ = m.Store.Update(func(d *storeDoc) (bool, error) {
					x := d.run(r.ID)
					if x == nil || x.Status != RunThinking || x.Job != r.Job {
						return false, nil
					}
					x.JobState = job.State
					return true, nil
				})
			}
			continue
		case "done":
			if job.Truncated {
				failure = fmt.Sprintf("job %d's answer was cut at the worker's output cap", r.Job)
				break
			}
			var o struct {
				Output string `json:"output"`
			}
			if err := m.Bus.CallJSON(m.Cfg.Modules.Worker, &o, "output", strconv.FormatInt(r.Job, 10)); err != nil {
				res.Errors = append(res.Errors, fmt.Sprintf("run %d: %v", r.ID, err))
				continue
			}
			answer = o.Output
		default:
			failure = fmt.Sprintf("job %d %s", r.Job, job.State)
			if job.Error != "" {
				failure += ": " + short(job.Error, 300)
			}
		}
		done, err := m.finish(r.ID, r.Job, job.State, answer, failure)
		if err != nil {
			res.Errors = append(res.Errors, fmt.Sprintf("run %d: %v", r.ID, err))
			continue
		}
		if done {
			res.Finished = append(res.Finished, r.ID)
		}
	}
	return res, nil
}

// finish closes a thinking run with its answer or its failure, once.
func (m *Module) finish(id, job int64, state, answer, failure string) (bool, error) {
	var r *Run
	var kept []*Proposal
	err := m.Store.Update(func(d *storeDoc) (bool, error) {
		r = d.run(id)
		if r == nil || r.Status != RunThinking || r.Job != job {
			r = nil
			return false, nil
		}
		r.JobState, r.Finished = state, now()
		if failure == "" {
			items, perr := ParseAnswer(answer)
			if perr != nil {
				failure = perr.Error()
			} else {
				kept, r.Skipped = m.keep(d, r, items)
				for _, p := range kept {
					r.Kept = append(r.Kept, p.ID)
				}
			}
		}
		if failure != "" {
			r.Status, r.Error = RunFailed, short(failure, 500)
			d.record(m.Actor, "run.failed", 0, r.ID, map[string]any{"error": r.Error})
		} else {
			r.Status = RunDone
			d.record(m.Actor, "run.done", 0, r.ID, map[string]any{"kept": len(r.Kept), "skipped": len(r.Skipped)})
		}
		d.trim(m.Cfg.Keep.Runs, m.Cfg.Keep.History)
		return true, nil
	})
	if err != nil || r == nil {
		return false, err
	}
	for _, p := range kept {
		m.emit(event{"added", subj(p.ID), fmt.Sprintf("proposal %d added by run %d: %s", p.ID, r.ID, short(p.Title, 80)),
			map[string]any{"proposal": p.ID, "title": p.Title, "category": p.Category, "proposed_by": Proposer, "run": r.ID, "project": p.Project}})
	}
	if r.Status == RunFailed {
		m.emit(event{"run.failed", runSubj(r.ID), fmt.Sprintf("proposer run %d failed: %s", r.ID, short(r.Error, 120)),
			map[string]any{"run": r.ID, "agent": r.Agent, "job": r.Job, "error": r.Error}})
	} else {
		m.emit(event{"run.done", runSubj(r.ID), fmt.Sprintf("proposer run %d: %d kept, %d skipped", r.ID, len(r.Kept), len(r.Skipped)),
			map[string]any{"run": r.ID, "agent": r.Agent, "job": r.Job, "kept": r.Kept, "skipped": r.Skipped}})
	}
	return true, nil
}

// keep turns parsed items into proposals: each through Clean, no repeated
// title, at most the count asked for.
func (m *Module) keep(d *storeDoc, r *Run, items []map[string]any) ([]*Proposal, []Skip) {
	var kept []*Proposal
	var skipped []Skip
	for _, it := range items {
		f, err := fieldsOf(it)
		title := short(strings.TrimSpace(f.Title), maxTitle)
		// The project must be one the pack named; anything else is dropped,
		// never the proposal (DECISIONS.md 52).
		dropped := ""
		if err == nil {
			if p, ok := resolveProject(f.Project, r.Projects); ok {
				f.Project = p
			} else {
				dropped, f.Project = short(strings.TrimSpace(f.Project), 200), ""
			}
			err = Clean(&f, &m.Cfg, true)
		}
		switch {
		case err != nil:
			skipped = append(skipped, Skip{title, err.Error()})
			continue
		case len(kept) >= r.Count:
			skipped = append(skipped, Skip{f.Title, fmt.Sprintf("over the %d asked for", r.Count)})
			continue
		}
		if k := d.knownTitle(f.Title); k != "" {
			skipped = append(skipped, Skip{f.Title, "repeats " + k})
			continue
		}
		t := now()
		p := &Proposal{ID: d.NextID, Fields: f, Status: StatusNew, ProposedBy: Proposer, Run: r.ID, Created: t, Updated: t}
		d.NextID++
		d.Proposals = append(d.Proposals, p)
		data := map[string]any{"title": p.Title, "category": p.Category}
		if p.Project != "" {
			data["project"] = p.Project
		}
		if dropped != "" {
			data["project_dropped"] = dropped + ": not a repository the pack named"
		}
		d.record(Proposer, "add", p.ID, r.ID, data)
		kept = append(kept, p)
	}
	return kept, skipped
}

// fieldsOf reads one item of an answer; wrong types are an error, unknown
// keys are ignored.
func fieldsOf(it map[string]any) (Fields, error) {
	var f Fields
	str := func(k string, dst *string) error {
		v, ok := it[k]
		if !ok || v == nil {
			return nil
		}
		s, ok := v.(string)
		if !ok {
			return fmt.Errorf("%s is not text", k)
		}
		*dst = s
		return nil
	}
	list := func(k string, dst *[]string) error {
		v, ok := it[k]
		if !ok || v == nil {
			return nil
		}
		arr, ok := v.([]any)
		if !ok {
			return fmt.Errorf("%s is not a list", k)
		}
		for _, x := range arr {
			s, ok := x.(string)
			if !ok {
				return fmt.Errorf("%s holds something other than text", k)
			}
			*dst = append(*dst, s)
		}
		return nil
	}
	for k, dst := range map[string]*string{"title": &f.Title, "summary": &f.Summary, "why": &f.Why, "first_step": &f.FirstStep,
		"category": &f.Category, "horizon": &f.Horizon, "effort": &f.Effort, "agent_hint": &f.AgentHint, "project": &f.Project} {
		if err := str(k, dst); err != nil {
			return f, err
		}
	}
	if err := list("tags", &f.Tags); err != nil {
		return f, err
	}
	if err := list("sources", &f.Sources); err != nil {
		return f, err
	}
	switch v := it["impact"].(type) {
	case nil:
	case float64:
		if v != float64(int(v)) {
			return f, fmt.Errorf("impact is not a whole number")
		}
		f.Impact = int(v)
	case string:
		n, err := strconv.Atoi(strings.TrimSpace(v))
		if err != nil {
			return f, fmt.Errorf("impact is not a number")
		}
		f.Impact = n
	default:
		return f, fmt.Errorf("impact is not a number")
	}
	return f, nil
}

// ParseAnswer finds the JSON in an agent's answer: one object with the key
// proposals, or a bare array, alone or inside a code fence or prose.
func ParseAnswer(answer string) ([]map[string]any, error) {
	s := strings.TrimSpace(answer)
	if s == "" {
		return nil, fmt.Errorf("the answer is empty")
	}
	var tries []string
	tries = append(tries, s)
	if i := strings.Index(s, "```"); i >= 0 {
		rest := s[i+3:]
		if nl := strings.IndexByte(rest, '\n'); nl >= 0 {
			rest = rest[nl+1:]
		}
		if j := strings.Index(rest, "```"); j >= 0 {
			tries = append(tries, strings.TrimSpace(rest[:j]))
		}
	}
	if i, j := strings.IndexByte(s, '{'), strings.LastIndexByte(s, '}'); i >= 0 && j > i {
		tries = append(tries, s[i:j+1])
	}
	// A bare array counts only when it is the outermost value, never one
	// inside an object that lacks the key proposals.
	if i, j := strings.IndexByte(s, '['), strings.LastIndexByte(s, ']'); i >= 0 && j > i {
		if o := strings.IndexByte(s, '{'); o < 0 || i < o {
			tries = append(tries, s[i:j+1])
		}
	}
	for _, t := range tries {
		var v any
		if json.Unmarshal([]byte(t), &v) != nil {
			continue
		}
		var arr []any
		switch x := v.(type) {
		case map[string]any:
			a, ok := x["proposals"].([]any)
			if !ok {
				continue
			}
			arr = a
		case []any:
			arr = x
		default:
			continue
		}
		out := make([]map[string]any, 0, len(arr))
		for _, e := range arr {
			if o, ok := e.(map[string]any); ok {
				out = append(out, o)
			} else {
				out = append(out, map[string]any{})
			}
		}
		if len(out) > 100 {
			out = out[:100]
		}
		return out, nil
	}
	return nil, fmt.Errorf("the answer holds no JSON object with proposals")
}

// TickResult says what one scheduled tick did.
type TickResult struct {
	Sync    SyncResult `json:"sync"`
	Started int64      `json:"started,omitempty"`
	Why     string     `json:"why"`
}

// Tick reads finished answers, then starts a run when proposer.every_hours
// says one is due and fewer than proposer.max_open proposals wait.
func (m *Module) Tick() (TickResult, error) {
	var t TickResult
	s, err := m.Sync()
	t.Sync = s
	if err != nil {
		return t, err
	}
	h := m.Cfg.Proposer.EveryHours
	if h == 0 {
		t.Why = "proposer.every_hours is 0: no scheduled runs"
		return t, nil
	}
	if err := m.mayRun(); err != nil {
		t.Why = err.Error()
		return t, nil
	}
	due := false
	err = m.Store.View(func(d *storeDoc) error {
		if a := d.activeRun(); a != nil {
			t.Why = fmt.Sprintf("run %d is still %s", a.ID, a.Status)
			return nil
		}
		open := 0
		for _, p := range d.Proposals {
			if p.Status == StatusNew {
				open++
			}
		}
		if open >= m.Cfg.Proposer.MaxOpen {
			t.Why = fmt.Sprintf("%d proposals wait for the human (proposer.max_open %d)", open, m.Cfg.Proposer.MaxOpen)
			return nil
		}
		if n := len(d.Runs); n > 0 {
			last, err := time.Parse(time.RFC3339, d.Runs[n-1].Created)
			if err == nil && time.Since(last) < time.Duration(h)*time.Hour {
				t.Why = fmt.Sprintf("the last run started at %s; next after %s", last.Format(time.RFC3339), last.Add(time.Duration(h)*time.Hour).Format(time.RFC3339))
				return nil
			}
		}
		due = true
		return nil
	})
	if err != nil || !due {
		return t, err
	}
	r, err := m.Propose(ProposeOpts{})
	if r != nil {
		t.Started = r.ID
	}
	if err != nil {
		t.Why = err.Error()
		return t, err
	}
	t.Why = "due"
	return t, nil
}
