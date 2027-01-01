package wf

import (
	"context"
	"embed"
	"encoding/json"
	"errors"
	"io"
	"os"
	"slices"
	"strconv"
	"strings"
)

//go:embed library/*.json
var library embed.FS

// request is one call; every op uses the fields it names in MODULE.md.
type request struct {
	Op         string            `json:"op"`
	ID         int64             `json:"id"`
	Name       string            `json:"name"`
	Definition json.RawMessage   `json:"definition"`
	Title      string            `json:"title"`
	Inputs     map[string]string `json:"inputs"`
	Dir        string            `json:"dir"`
	Agents     Agents            `json:"agents"`
	Start      bool              `json:"start"`
	Step       string            `json:"step"`
	Round      int               `json:"round"`
	Note       string            `json:"note"`
}

const (
	maxRequest = 512 << 10
	maxNote    = 8000
)

// open ops change nothing that costs or decides; everything else is the human's.
var openOps = []string{"definitions", "definition", "validate", "create", "list", "get", "status", "config"}

func handle(q request) (any, error) {
	c, err := loadConfig()
	if err != nil {
		return nil, err
	}
	switch q.Op {
	case "config":
		return c, nil
	case "validate":
		d, err := parseDefinition(q.Definition)
		if err != nil {
			return nil, err
		}
		return map[string]any{"name": d.Name, "steps": len(d.Steps)}, nil
	}
	if !slices.Contains(openOps, q.Op) {
		if !slices.Contains([]string{"save", "forget", "update", "start", "begin", "approve", "reject", "reopen", "retry", "tell", "note", "pause", "resume", "revoke", "stop", "remove", "text", "handoff", "tick"}, q.Op) {
			return nil, fail("invalid", "unknown op %q; see MODULE.md", q.Op)
		}
		if !c.human() {
			return nil, fail("forbidden", "only the human may %s", q.Op)
		}
	}
	if len(q.Note) > maxNote {
		return nil, fail("invalid", "note: longer than %d bytes", maxNote)
	}
	s, err := openStore()
	if err != nil {
		return nil, err
	}
	q.Note = strings.TrimSpace(strings.ToValidUTF8(strings.ReplaceAll(q.Note, "\x00", ""), ""))
	switch q.Op {
	case "definitions":
		return s.definitions()
	case "definition":
		d, source, err := s.definition(q.Name)
		return map[string]any{"definition": d, "source": source}, err
	case "save":
		d, err := parseDefinition(q.Definition)
		if err != nil {
			return nil, err
		}
		if err := writeFile(s.path("definitions", d.Name+".json"), d); err != nil {
			return nil, err
		}
		return map[string]any{"name": d.Name}, nil
	case "forget":
		if !nameRE.MatchString(q.Name) {
			return nil, fail("invalid", "name: %q is not a workflow name", line(q.Name, 80))
		}
		err := os.Remove(s.path("definitions", q.Name+".json"))
		if errors.Is(err, os.ErrNotExist) {
			err = fail("not_found", "no saved workflow %s; the ones that came with the module stay", q.Name)
		}
		return map[string]any{"name": q.Name}, err
	case "status":
		return map[string]any{"engine": s.alive()}, nil
	case "tick":
		return map[string]any{"ticked": true}, tickOnce(c, s)
	case "list":
		return s.list(c.human())
	case "create", "update":
		r, err := s.create(c, q)
		if err != nil {
			return nil, err
		}
		return r.view(true), nil
	case "remove":
		if err := s.orphan(c, q.ID); err != nil {
			return nil, err
		}
		unlock, err := s.lock("lock", true)
		if err != nil {
			return nil, err
		}
		defer unlock()
		r, err := s.read(q.ID)
		if err != nil {
			return nil, err
		}
		if r.active() || len(r.Cancels) > 0 || r.Unstamp != 0 {
			return nil, fail("conflict", "run %d still runs: stop it first", q.ID)
		}
		_ = os.RemoveAll(s.path("papers", strconv.FormatInt(q.ID, 10)))
		return map[string]any{"id": q.ID}, os.Remove(s.runFile(q.ID))
	}
	if q.Op == "get" || q.Op == "text" || q.Op == "handoff" {
		r, err := s.read(q.ID)
		if err != nil {
			return nil, err
		}
		switch q.Op {
		case "get":
			return r.view(c.human()), nil
		case "handoff":
			if r.Papers == "" {
				return nil, fail("not_found", "run %d keeps no papers", q.ID)
			}
			return map[string]any{"path": r.handoffPath(), "text": r.handoff()}, nil
		}
		st, step := r.Steps[q.Step], r.Definition.find(q.Step)
		if step == nil {
			return nil, fail("not_found", "no step %s", line(q.Step, 80))
		}
		if st == nil {
			st = &StepState{}
		}
		return map[string]any{"report": st.Report, "prompt": step.Prompt}, nil
	}
	return s.decide(c, q)
}

// ---- the library -------------------------------------------------------------------------

type entry struct {
	Name        string  `json:"name"`
	Title       string  `json:"title"`
	Description string  `json:"description,omitempty"`
	When        string  `json:"when,omitempty"`
	Source      string  `json:"source"` // built-in or saved
	Project     bool    `json:"project"`
	NeedsDir    bool    `json:"needs_dir"`
	Steps       int     `json:"steps"`
	Inputs      []Input `json:"inputs"`
}

func (s Store) definition(name string) (Definition, string, error) {
	if !nameRE.MatchString(name) {
		return Definition{}, "", fail("invalid", "name: %q is not a workflow name", line(name, 80))
	}
	raw, err := os.ReadFile(s.path("definitions", name+".json"))
	if err == nil {
		d, err := parseDefinition(raw)
		return d, "saved", err
	}
	raw, err = library.ReadFile("library/" + name + ".json")
	if err != nil {
		return Definition{}, "", fail("not_found", "no workflow %s", name)
	}
	d, err := parseDefinition(raw)
	return d, "built-in", err
}

func (s Store) definitions() (any, error) {
	names := []string{}
	built, _ := library.ReadDir("library")
	saved, err := os.ReadDir(s.path("definitions"))
	if err != nil {
		return nil, err
	}
	for _, f := range append(built, saved...) {
		if n, ok := strings.CutSuffix(f.Name(), ".json"); ok && !slices.Contains(names, n) {
			names = append(names, n)
		}
	}
	slices.Sort(names)
	list := []entry{}
	for _, n := range names {
		d, source, err := s.definition(n)
		if err != nil {
			list = append(list, entry{Name: n, Title: n, Description: line(err.Error(), 300), Source: "broken", Inputs: []Input{}})
			continue
		}
		list = append(list, entry{d.Name, d.Title, d.Description, d.When, source, d.Project != nil, needsDir(d.Steps), len(d.Steps), append([]Input{}, d.Inputs...)})
	}
	return map[string]any{"definitions": list}, nil
}

// ---- making and starting a run ---------------------------------------------------------------

// create writes a draft, or starts it at once for the human. update replaces a draft.
func (s Store) create(c Config, q request) (*Run, error) {
	var d Definition
	var err error
	var name string
	if len(q.Definition) == 0 && q.Name == "" {
		return nil, fail("invalid", "create needs a name from the library or a definition")
	}
	if len(q.Definition) > 0 && json.Unmarshal(q.Definition, &name) != nil {
		d, err = parseDefinition(q.Definition)
	} else {
		if name == "" {
			name = q.Name
		}
		d, _, err = s.definition(name)
	}
	if err != nil {
		return nil, err
	}
	r := &Run{Title: line(q.Title, 200), Definition: d, Inputs: map[string]string{}, Agents: q.Agents, Status: runDraft,
		CreatedBy: actor(), Created: now(), Steps: map[string]*StepState{}}
	if r.Title == "" {
		r.Title = d.Title
	}
	for _, a := range []string{q.Agents.Text, q.Agents.Full} {
		if a != "" && !agentRE.MatchString(a) {
			return nil, fail("invalid", "agents: %q is not an agent name", line(a, 100))
		}
	}
	for _, in := range d.Inputs {
		v, given := q.Inputs[in.Name]
		if v = strings.TrimSpace(v); !given {
			v = in.Default
		}
		if err := in.fits(v); err != nil {
			return nil, err
		}
		r.Inputs[in.Name] = v
		delete(q.Inputs, in.Name)
	}
	for k := range q.Inputs {
		return nil, fail("invalid", "inputs: %s has no input %q", d.Name, line(k, 80))
	}
	if q.Dir != "" {
		if r.Dir, err = checkDir(q.Dir); err != nil {
			return nil, err
		}
	}
	if q.Start && !c.human() {
		return nil, fail("forbidden", "only the human may start a run; leave out start and the draft waits for them")
	}
	unlock, err := s.lock("lock", true)
	if err != nil {
		return nil, err
	}
	defer unlock()
	if q.Op == "update" {
		old, err := s.read(q.ID)
		if err != nil {
			return nil, err
		}
		if old.Status != runDraft {
			return nil, fail("conflict", "run %d has started: only a draft can be changed", q.ID)
		}
		r.ID, r.CreatedBy, r.Created = old.ID, old.CreatedBy, old.Created
	} else {
		if !c.human() {
			runs, err := s.all()
			if err != nil {
				return nil, err
			}
			n := 0
			for _, x := range runs {
				if x.Status == runDraft && !slices.Contains(append([]string{"local"}, c.Gates.HumanActors...), x.CreatedBy) {
					n++
				}
			}
			if n >= c.Limits.MaxDrafts {
				return nil, fail("conflict", "%d drafts of agents wait for the human already (limits.max_drafts)", n)
			}
		}
		if r.ID, err = s.next(); err != nil {
			return nil, err
		}
	}
	if q.Start {
		if err := r.start(c, s); err != nil {
			return nil, err
		}
	}
	if err := s.save(r); err != nil {
		return nil, err
	}
	s.prune(c.Keep.Runs)
	if q.Op == "create" {
		s.record(r, "created", "", "Workflow drafted: "+r.Title)
	}
	if q.Start {
		s.record(r, "started", "", "Workflow started: "+r.Title)
	}
	return r, nil
}

func (s Store) record(r *Run, what, step, summary string) {
	_ = newBus().emit(context.Background(), newEvent(r, what, step, summary))
}

func (r *Run) start(c Config, s Store) error {
	for _, in := range r.Definition.Inputs {
		if in.Required && r.Inputs[in.Name] == "" {
			return fail("invalid", "fill in first: %s", in.Name)
		}
	}
	if r.Dir == "" && needsDir(r.Definition.Steps) {
		return fail("invalid", "this workflow works in a project directory: give dir")
	}
	if r.Dir != "" {
		dir, err := checkDir(r.Dir)
		if err != nil {
			return err
		}
		if dir != r.Dir {
			return fail("conflict", "dir now leads to %s: give it again", dir)
		}
	}
	co := (*Coordinator)(nil)
	if r.Definition.Project != nil {
		co = r.Definition.Project.Coordinator
	}
	if c.Modules.Dispatcher == "" {
		if s := r.autoStep(c, r.Definition.Steps); s != "" || (co != nil && r.agent(c, co.Agent, false) == "auto") {
			if s == "" {
				s = "coordinator"
			}
			return fail("config", "%s asks for the agent \"auto\", and there is no dispatcher (modules.dispatcher): name an agent", s)
		}
	}
	if r.Definition.Project != nil {
		if err := r.makePapers(c, s); err != nil {
			return err
		}
	}
	r.Status, r.Started, r.Budget = runRunning, now(), r.Definition.jobs(c)
	if co != nil {
		r.Coord = &CoordState{}
		r.tell("", "The project has started. Write down what is already known, and tell the human what is unclear before the first stage ends.")
	}
	return nil
}

func (r *Run) autoStep(c Config, steps []Step) string {
	for _, s := range steps {
		if s.kind() == "agent" && r.agent(c, s.Agent, s.Needs == "full") == "auto" {
			return "step " + s.ID
		}
		if id := r.autoStep(c, s.Steps); id != "" {
			return id
		}
	}
	return ""
}

// ---- the human's decisions ----------------------------------------------------------------------

func (s Store) decide(c Config, q request) (any, error) {
	var what, summary string
	r, err := s.change(q.ID, func(r *Run) error {
		var err error
		what, summary, err = r.decision(c, s, &q)
		return err
	})
	if err != nil {
		return nil, err
	}
	s.record(r, what, q.Step, summary+": "+r.Title)
	if r.Unstamp != 0 { // at once, and by the engine when this gets no answer
		if x, err := s.release(c, r); err == nil {
			r = x
		}
	}
	return r.view(true), nil
}

// waitingStep finds the step a decision is about; without a name it must be the
// only one that waits like that.
func (r *Run) waitingStep(q *request, states ...string) (*Step, *StepState, error) {
	if !r.active() {
		return nil, nil, fail("conflict", "run %d is %s", r.ID, r.Status)
	}
	if q.Step == "" {
		var found []string
		for _, p := range r.paths() {
			if slices.Contains(states, r.Steps[p].Status) {
				found = append(found, p)
			}
		}
		if len(found) == 0 {
			return nil, nil, fail("conflict", "no step of run %d waits for that", r.ID)
		}
		if len(found) > 1 {
			return nil, nil, fail("conflict", "%d steps of run %d wait for that: name one", len(found), r.ID)
		}
		q.Step = found[0]
	}
	step, st := r.Definition.find(q.Step), r.Steps[q.Step]
	if step == nil {
		return nil, nil, fail("not_found", "no step %s", line(q.Step, 80))
	}
	if st == nil || !slices.Contains(states, st.Status) {
		return nil, nil, fail("conflict", "step %s does not wait for that", q.Step)
	}
	if q.Round != 0 && q.Round != st.Round {
		return nil, nil, fail("conflict", "step %s is in round %d by now: look at it again", q.Step, st.Round)
	}
	return step, st, nil
}

func (r *Run) decision(c Config, s Store, q *request) (what, summary string, err error) {
	if q.Op != "tell" {
		r.askAnew()
	}
	switch q.Op {
	case "start":
		if r.Status != runDraft {
			return "", "", fail("conflict", "run %d has started already", r.ID)
		}
		return "started", "Workflow started", r.start(c, s)
	case "begin":
		_, st, err := r.waitingStep(q, stStart)
		if err != nil {
			return "", "", err
		}
		st.Status = stReady
		if q.Note != "" {
			st.Remarks = strings.TrimSpace(st.Remarks + "\nThe human adds, word for word: " + q.Note)
			r.decide(q.Step, "note", q.Note)
		}
		return "begun", "Stage started", nil
	case "approve":
		step, st, err := r.waitingStep(q, stReview, stGate)
		if err != nil {
			return "", "", err
		}
		if st.Status == stGate {
			st.Value = q.Note
		}
		st.Status, st.Note, st.Finished = stDone, q.Note, now()
		r.decide(q.Step, "approved", q.Note)
		text := "The human accepted the stage \"" + step.title() + "\"."
		if q.Note != "" {
			text += " They added, word for word: " + q.Note
		}
		r.tell(q.Step, text)
		return "approved", "Step accepted", nil
	case "reject":
		if q.Note == "" {
			return "", "", fail("invalid", "note: say what should change")
		}
		step, st, err := r.waitingStep(q, stReview, stGate)
		if err != nil {
			return "", "", err
		}
		r.decide(q.Step, "rejected", q.Note)
		if st.Status == stGate {
			st.Status, st.Note = stFailed, q.Note
			r.halt(runStopped, step.title()+": "+line(q.Note, 500))
			return "rejected", "Gate refused, workflow stopped", nil
		}
		st.again("The human asks for changes, word for word: " + q.Note)
		r.tell("", "The human asked for changes in the stage \""+step.title()+"\", word for word: "+q.Note+" Its agent already knows.")
		return "rejected", "Changes asked for", nil
	case "reopen":
		return "reopened", "Step reopened", r.reopen(q)
	case "retry":
		return "retried", "Tried again", r.retry(q)
	case "tell":
		return "told", "The human wrote to the agent of a step", r.say(c, q)
	case "note":
		if r.Definition.Project == nil {
			return "", "", fail("conflict", "run %d is no project: it has no handoff to put a note in", r.ID)
		}
		if q.Note == "" || !r.active() {
			return "", "", fail("conflict", "a note needs a text and a run that goes on")
		}
		r.decide("project", "note", q.Note)
		r.tell("", "The human says about the whole project, word for word: "+q.Note)
		return "noted", "Note added", nil
	case "pause":
		if r.Status != runRunning {
			return "", "", fail("conflict", "run %d is %s", r.ID, r.Status)
		}
		r.Status = runPaused
		return "paused", "Workflow paused", nil
	case "resume":
		if r.Status != runPaused {
			return "", "", fail("conflict", "run %d is %s", r.ID, r.Status)
		}
		if r.Jobs >= r.Budget {
			r.Budget = r.Jobs + r.Definition.jobs(c)
		}
		r.Status, r.Error = runRunning, ""
		return "resumed", "Workflow resumed", nil
	case "revoke":
		if !r.Stamp.live() {
			return "", "", fail("conflict", "run %d has no approval of its own to take back", r.ID)
		}
		r.unstamp()
		if r.Status == runRunning { // a job that runs already ends as usual
			r.Status, r.Error = runPaused, texts(c.Output.Locale)("stamp.taken", "{why}", "")
		}
		return "revoked", "Approval of the run taken back", nil
	case "stop":
		if !r.active() {
			return "", "", fail("conflict", "run %d is %s", r.ID, r.Status)
		}
		r.halt(runStopped, line(q.Note, 500))
		return "stopped", "Workflow stopped", nil
	}
	return "", "", fail("invalid", "unknown op %q", q.Op)
}

// again sends a step back to its agent with something to say.
func (st *StepState) again(remarks string) {
	st.Status, st.Round, st.Attempt, st.Limited, st.Value = stReady, st.Round+1, 0, 0, nil
	st.Error, st.NotUntil, st.Note, st.Remarks, st.Finished = "", "", "", st.withUnread(remarks), ""
	st.Unread = nil
}

// reopen sends an accepted top-level step back to work. Everything built on it
// is done again in its turn, and accepted again.
func (r *Run) reopen(q *request) error {
	if q.Note == "" {
		return fail("invalid", "note: say what should change")
	}
	if r.Status != runDone && !r.active() {
		return fail("conflict", "run %d is %s", r.ID, r.Status)
	}
	steps := r.Definition.Steps
	k := slices.IndexFunc(steps, func(s Step) bool { return s.ID == q.Step })
	if k < 0 {
		return fail("not_found", "no such stage: only a step of the first level can be reopened")
	}
	if st := r.Steps[q.Step]; st == nil || st.Status != stDone || steps[k].kind() != "agent" {
		return fail("conflict", "only an accepted agent step can be reopened")
	}
	built := map[string]bool{q.Step: true}
	var later []int
	for i := k + 1; i < len(steps); i++ {
		if slices.ContainsFunc(after(steps, i), func(a string) bool { return built[a] }) {
			built[steps[i].ID] = true
			later = append(later, i)
		}
	}
	for p, st := range r.Steps {
		if head, _, _ := strings.Cut(p, "/"); st.Job != nil && built[head] {
			return fail("conflict", "step %s is working on this result: wait until it ends, or stop the run", p)
		}
	}
	repeat := []string{}
	for _, i := range later {
		id := steps[i].ID
		st := r.Steps[id]
		if st == nil {
			continue
		}
		repeat = append(repeat, steps[i].title())
		for p := range r.Steps {
			if strings.HasPrefix(p, id+"/") {
				delete(r.Steps, p)
			}
		}
		if steps[i].kind() == "agent" && st.Report != "" {
			st.Status, st.Value = "", nil
			st.Remarks = "An earlier stage has changed since: do this one again on the new result, and say what changed."
			st.Whole = true
		} else if delete(r.Steps, id); len(st.Said) > 0 && steps[i].kind() == "agent" {
			r.Steps[id] = &StepState{Said: st.Said, Remarks: st.Remarks, Tries: st.Tries} // what the human wrote still waits for it
		}
	}
	r.Steps[q.Step].again("The human accepted this and then reopened it, word for word: " + q.Note)
	r.decide(q.Step, "reopened", q.Note)
	text := "The human reopened the stage \"" + steps[k].title() + "\", word for word: " + q.Note + " Its agent already knows."
	if len(repeat) > 0 {
		text += " To be done again after it: " + strings.Join(repeat, ", ") + "."
	}
	r.tell("", text)
	if r.Status == runDone {
		r.Status, r.Finished, r.Output = runRunning, "", ""
	}
	return nil
}

// retry gives failed steps another go; a failed run goes on from there.
func (r *Run) retry(q *request) error {
	if r.Status != runFailed && !r.active() {
		return fail("conflict", "run %d is %s", r.ID, r.Status)
	}
	// The human need not wait for a usage limit that they lifted.
	early := func(st *StepState) bool { return st.Status == stReady && st.Limited > 0 && !due(st) }
	if q.Step != "" && (r.Steps[q.Step] == nil || r.Steps[q.Step].Status != stFailed && !early(r.Steps[q.Step])) {
		return fail("conflict", "step %s has not failed", line(q.Step, 80))
	}
	n := 0
	for _, p := range r.paths() {
		st, s := r.Steps[p], r.Definition.find(p)
		if st == nil || (st.Status != stFailed && st.Status != stCancelled && !early(st)) || (r.Status != runFailed && q.Step != "" && p != q.Step) {
			continue
		}
		n++
		if s.kind() == "agent" {
			st.Status, st.Attempt, st.Limited, st.Error, st.NotUntil, st.Finished = stReady, 0, 0, "", "", ""
			if q.Note != "" && (q.Step == "" || p == q.Step) {
				st.Remarks = strings.TrimSpace(st.Remarks + "\nThe human adds, word for word: " + q.Note)
			}
			continue
		}
		delete(r.Steps, p)
		for x := range r.Steps {
			if strings.HasPrefix(x, p+"/") {
				delete(r.Steps, x)
			}
		}
	}
	if n == 0 && r.Status != runFailed {
		return fail("conflict", "nothing of run %d has failed", r.ID)
	}
	r.decide(q.Step, "note", q.Note)
	if r.Status == runFailed {
		r.Status, r.Error, r.Finished = runRunning, "", ""
	}
	return nil
}

// ---- what callers see -------------------------------------------------------------------------------

// Wait is one thing that waits for the human.
type Wait struct {
	Step  string `json:"step,omitempty"`
	Title string `json:"title,omitempty"`
	What  string `json:"what"` // draft, start, review, gate, failed, stamp or budget
	Stamp int64  `json:"approval,omitempty"`
}

func (r *Run) waits() []Wait {
	out := []Wait{}
	if r.Status == runDraft {
		return append(out, Wait{What: "draft"})
	}
	if !r.active() {
		return out
	}
	if r.Status == runPaused && r.Jobs >= r.Budget {
		out = append(out, Wait{What: "budget"})
	}
	if r.Stamp != nil && r.Stamp.State == stampPending { // of the whole run, so it names no step
		out = append(out, Wait{What: "stamp", Stamp: r.Stamp.ID})
	}
	for _, p := range r.paths() {
		st, s := r.Steps[p], r.Definition.find(p)
		switch {
		case slices.Contains([]string{stStart, stReview, stGate, stFailed}, st.Status):
			out = append(out, Wait{Step: p, Title: s.title(), What: st.Status})
		case st.Job != nil && st.Job.State == "pending_approval":
			out = append(out, Wait{p, s.title(), "stamp", st.Job.Approval})
		}
	}
	if r.Coord != nil && r.Coord.Turn.Job != nil && r.Coord.Turn.Job.State == "pending_approval" {
		out = append(out, Wait{Step: coordPath, What: "stamp", Stamp: r.Coord.Turn.Job.Approval})
	}
	return out
}

type runHead struct {
	ID        int64  `json:"id"`
	Title     string `json:"title"`
	Workflow  string `json:"workflow"`
	Project   bool   `json:"project"`
	Status    string `json:"status"`
	Error     string `json:"error,omitempty"`
	Dir       string `json:"dir,omitempty"`
	CreatedBy string `json:"created_by"`
	Created   string `json:"created_at"`
	Started   string `json:"started_at,omitempty"`
	Finished  string `json:"finished_at,omitempty"`
	Changed   string `json:"changed_at"`
	Done      int    `json:"done"`
	Total     int    `json:"total"`
	Jobs      int    `json:"jobs"`
	Budget    int    `json:"budget,omitempty"`
	Waits     []Wait `json:"waits"`
}

func (r *Run) head(words bool) runHead {
	h := runHead{r.ID, r.Title, r.Definition.Name, r.Definition.Project != nil, r.Status, r.Error, r.Dir, r.CreatedBy, r.Created, r.Started, r.Finished, r.Changed,
		0, len(r.Definition.Steps), r.Jobs, r.Budget, r.waits()}
	if !words && (r.Status == runStopped || (r.Status == runPaused && r.Jobs < r.Budget)) {
		h.Error = "" // why it was stopped, or its approval refused, is the human's note
	}
	for _, s := range r.Definition.Steps {
		if r.Steps[s.ID].final() {
			h.Done++
		}
	}
	return h
}

func (s Store) list(words bool) (any, error) {
	runs, err := s.all()
	if err != nil {
		return nil, err
	}
	heads, waiting := []runHead{}, 0
	for _, r := range runs {
		h := r.head(words)
		if len(h.Waits) > 0 {
			waiting++
		}
		heads = append(heads, h)
	}
	return map[string]any{"runs": heads, "waiting": waiting, "engine": s.alive()}, nil
}

type stepView struct {
	Path     string   `json:"path"`
	ID       string   `json:"id"`
	Title    string   `json:"title"`
	Kind     string   `json:"kind"`
	Section  string   `json:"section,omitempty"`
	Depth    int      `json:"depth,omitempty"`
	Status   string   `json:"status"` // pending until its turn comes
	Round    int      `json:"round,omitempty"`
	WaitsFor []string `json:"waits_for,omitempty"`
	Agent    string   `json:"agent,omitempty"`
	Needs    string   `json:"needs,omitempty"`
	Skill    string   `json:"skill,omitempty"`
	Tools    string   `json:"tools,omitempty"`
	Keeps    bool     `json:"keep_session,omitempty"`
	Assert   *Assert  `json:"assert,omitempty"`
	Job      *Job     `json:"job,omitempty"`
	Error    string   `json:"error,omitempty"`
	Until    string   `json:"limit_until,omitempty"` // it starts again by itself then
	Started  string   `json:"started_at,omitempty"`
	Finished string   `json:"finished_at,omitempty"`
	Reopens  bool     `json:"reopens,omitempty"`
	Prompt   string   `json:"prompt,omitempty"`
	Test     string   `json:"test,omitempty"`
	Note     string   `json:"note,omitempty"`
	Remarks  string   `json:"remarks,omitempty"`
	Report   string   `json:"report,omitempty"`
	Said     []Said   `json:"said,omitempty"`
	Unread   []string `json:"unread,omitempty"`
	Tries    []Try    `json:"tries,omitempty"`
	Cut      bool     `json:"cut,omitempty"` // the whole text comes from the op text
}

type runView struct {
	runHead
	Steps       []stepView        `json:"steps"`
	Stamp       *RunStamp         `json:"stamp,omitempty"`
	Papers      string            `json:"papers,omitempty"`
	PapersError string            `json:"papers_error,omitempty"`
	Inputs      map[string]string `json:"inputs,omitempty"`
	Agents      Agents            `json:"agents,omitzero"`
	Output      string            `json:"output,omitempty"`
	Decisions   []Decision        `json:"decisions,omitempty"`
	Coordinator *coordView        `json:"coordinator,omitempty"`
	Definition  *Definition       `json:"definition,omitempty"` // of a draft, to edit
}

type coordView struct {
	Working bool   `json:"working"`
	Queued  int    `json:"queued"`
	Word    string `json:"word,omitempty"`
	Notes   string `json:"notes,omitempty"`
	At      string `json:"at,omitempty"`
	Error   string `json:"error,omitempty"`
	Job     *Job   `json:"job,omitempty"`
}

// view shows a run. What agents reported and the human said is for the human
// only; anyone else sees the states.
func (r *Run) view(words bool) runView {
	v := runView{runHead: r.head(words), Steps: []stepView{}, Stamp: r.Stamp, Papers: r.Papers, PapersError: r.PapersErr}
	if !words && r.Stamp != nil { // the human's reason may stand in what the worker said
		x := *r.Stamp
		x.Error, x.Doubt = "", ""
		v.Stamp = &x
	}
	if words {
		v.Inputs, v.Agents, v.Output, v.Decisions = r.Inputs, r.Agents, r.Output, r.Decisions
		if r.Status == runDraft {
			v.Definition = &r.Definition
		}
	}
	room := 500 << 10 // the answer of a run is at most 1 MiB
	r.walk(func(s *Step, p string, depth int) {
		x := stepView{Path: p, ID: s.ID, Title: s.title(), Kind: s.kind(), Section: s.Section, Depth: depth, Status: "pending", Needs: s.Needs, Skill: s.Skill, Tools: s.Tools, Keeps: s.Keep, Assert: s.Assert, Agent: s.Agent}
		st := r.Steps[p]
		if st != nil && st.Status != "" {
			x.Status, x.Round, x.Job, x.Error, x.Started, x.Finished = st.Status, st.Round, st.Job, st.Error, st.Started, st.Finished
			if st.Status == stReady && st.Limited > 0 && !due(st) {
				x.Until = st.NotUntil
			}
			if st.By != "" {
				x.Agent = st.By
			}
		} else if depth == 0 {
			for _, a := range r.before(s.ID) {
				if !r.Steps[a].final() {
					x.WaitsFor = append(x.WaitsFor, r.Definition.find(a).title())
				}
			}
		}
		x.Reopens = depth == 0 && x.Kind == "agent" && x.Status == stDone && (r.active() || r.Status == runDone)
		if words {
			most := 6000
			if room < 100<<10 {
				most = 200
			}
			x.Prompt, x.Test = cut(s.Prompt, min(most, 2000)), s.Test
			x.Cut = len(s.Prompt) > len(x.Prompt)
			if st != nil {
				x.Note, x.Remarks, x.Report = st.Note, cut(st.Remarks, 2000), cut(st.Report, most)
				x.Cut = x.Cut || len(st.Report) > len(x.Report)
				x.Said, x.Unread, x.Tries = st.Said, st.Unread, st.Tries
			}
			room -= len(x.Prompt) + len(x.Test) + len(x.Note) + len(x.Remarks) + len(x.Report)
		}
		v.Steps = append(v.Steps, x)
	})
	if c := r.Coord; c != nil {
		v.Coordinator = &coordView{Working: c.Turn.Job != nil, Queued: len(c.Queue), At: c.At, Error: c.Turn.Error, Job: c.Turn.Job}
		if words {
			v.Coordinator.Word, v.Coordinator.Notes = c.Word, c.Notes
		}
	}
	return v
}

// ---- the api entrypoint --------------------------------------------------------------------------------

func document(op string, data any, err error) ([]byte, int) {
	doc := map[string]any{"ok": err == nil, "op": op}
	code := 0
	if err != nil {
		doc["error"] = map[string]string{"code": codeOf(err), "message": err.Error()}
		code = exitCodes[codeOf(err)]
	} else {
		doc["data"] = data
	}
	var b strings.Builder
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(doc)
	return []byte(b.String()), code
}

func readRequest(in io.Reader) (request, error) {
	var q request
	raw, err := io.ReadAll(io.LimitReader(in, maxRequest+1))
	if err != nil {
		return q, err
	}
	if len(raw) > maxRequest {
		return q, fail("invalid", "a request is at most %d KiB", maxRequest>>10)
	}
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&q); err != nil {
		return q, fail("invalid", "the api entrypoint reads one JSON request on stdin, for example {\"op\":\"list\"}: %v", err)
	}
	return q, nil
}

// API answers one JSON request with one JSON document.
func API(in io.Reader, out io.Writer) int {
	q, err := readRequest(in)
	var data any
	if err == nil {
		data, err = handle(q)
	}
	doc, code := document(q.Op, data, err)
	_, _ = out.Write(doc)
	return code
}
