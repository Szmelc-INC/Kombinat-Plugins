package wf

import (
	"bytes"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"
)

// Definition is one workflow: what it asks for and the steps it takes.
type Definition struct {
	Name        string   `json:"name"`
	Title       string   `json:"title"`
	Description string   `json:"description,omitempty"`
	When        string   `json:"when,omitempty"` // what kind of request it fits
	Inputs      []Input  `json:"inputs,omitempty"`
	Agents      Agents   `json:"agents,omitzero"`
	MaxJobs     int      `json:"max_jobs,omitempty"`
	Project     *Project `json:"project,omitempty"`
	Output      string   `json:"output,omitempty"`
	Steps       []Step   `json:"steps"`
}

// Input is a value the run needs before it starts; prompts name it {{NAME}}.
type Input struct {
	Name     string   `json:"name"`
	Label    string   `json:"label,omitempty"`
	Type     string   `json:"type,omitempty"` // line (default), text, number, yesno or choice
	Required bool     `json:"required,omitempty"`
	Default  string   `json:"default,omitempty"`
	Choices  []string `json:"choices,omitempty"`
}

// Project turns a workflow into a staged project: papers in the project's
// directory that the stages hand over, and an optional coordinator.
type Project struct {
	Coordinator *Coordinator `json:"coordinator,omitempty"`
}

// Coordinator keeps the notes of a project between its stages.
type Coordinator struct {
	Agent  string `json:"agent,omitempty"`
	Model  string `json:"model,omitempty"`
	Effort string `json:"effort,omitempty"`
	Prompt string `json:"prompt,omitempty"`
}

// Step is one step. Which fields count depends on Kind.
type Step struct {
	ID      string    `json:"id"`
	Kind    string    `json:"kind,omitempty"` // agent (default), gate, check, loop or foreach
	Title   string    `json:"title,omitempty"`
	Section string    `json:"section,omitempty"`
	After   *[]string `json:"after,omitempty"` // earlier steps it waits for; left out = the step before
	When    *Cond     `json:"when,omitempty"`  // skipped when it does not hold

	// agent
	Prompt     string `json:"prompt,omitempty"`
	Skill      string `json:"skill,omitempty"`
	Test       string `json:"test,omitempty"`
	Needs      string `json:"needs,omitempty"` // none (default), read or full
	Agent      string `json:"agent,omitempty"`
	Model      string `json:"model,omitempty"`
	Effort     string `json:"effort,omitempty"`
	Role       string `json:"role,omitempty"`
	Complexity int    `json:"complexity,omitempty"`
	Output     string `json:"output,omitempty"` // text (default), json or yesno
	Retries    int    `json:"retries,omitempty"`
	Start      string `json:"start,omitempty"` // auto (default) or manual
	Review     bool   `json:"review,omitempty"`
	OnFail     string `json:"on_fail,omitempty"`      // stop, continue or wait
	Tools      string `json:"tools,omitempty"`        // a set of MCP servers in the worker's config
	Keep       bool   `json:"keep_session,omitempty"` // done again, it goes on with its conversation

	// gate
	Message string `json:"message,omitempty"`

	// check
	Condition *Cond   `json:"condition,omitempty"`
	Assert    *Assert `json:"assert,omitempty"` // instead of a condition: the assertions module looks at the world

	// loop and foreach
	Until       *Cond  `json:"until,omitempty"`
	Max         int    `json:"max,omitempty"`
	OnExhausted string `json:"on_exhausted,omitempty"` // fail (default) or continue
	Items       string `json:"items,omitempty"`
	Parallel    int    `json:"parallel,omitempty"`
	Steps       []Step `json:"steps,omitempty"`
}

// Assert is a question for the assertions module: Name, an assertion of the
// human's config there, or one declared here. That module checks the fields.
type Assert struct {
	Name    string `json:"name,omitempty"`
	Kind    string `json:"kind,omitempty"` // file, json, git or port; never a command
	Path    string `json:"path,omitempty"`
	Matches string `json:"matches,omitempty"`
	Clean   bool   `json:"clean,omitempty"`
	Since   string `json:"since,omitempty"`
	Port    int    `json:"port,omitempty"`
	Not     bool   `json:"not,omitempty"`
}

// Cond compares two texts, or joins conditions.
type Cond struct {
	Left  string `json:"left,omitempty"`
	Op    string `json:"op,omitempty"`
	Right string `json:"right,omitempty"`
	All   []Cond `json:"all,omitempty"`
	Any   []Cond `json:"any,omitempty"`
}

// Hard limits of a definition; the runtime limits are in the config.
const (
	maxDefinition = 256 << 10
	maxSteps      = 100
	maxDepth      = 4
	maxLoop       = 20
	maxItems      = 50
	maxRetries    = 3
	defaultJobs   = 30
)

var (
	nameRE  = regexp.MustCompile(`^[a-z][a-z0-9]*(-[a-z0-9]+)*$`)
	stepRE  = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,31}$`)
	inputRE = regexp.MustCompile(`^[\pL\pN][\pL\pN _()/-]{0,79}$`)
	refRE   = regexp.MustCompile(`\{\{\s*([^{}]*?)\s*\}\}`)
)

var (
	reserved  = []string{"run", "item", "loop"}
	runFields = []string{"id", "title", "dir", "papers", "started"}
	kinds     = []string{"agent", "gate", "check", "loop", "foreach"}
	ops       = []string{"equals", "not_equals", "contains", "not_contains", "matches", "empty", "not_empty", "gt", "lt", "yes", "no"}
	asserts   = []string{"file", "json", "git", "port"}
	roles     = []string{"classify", "extract", "summarize", "translate", "chat", "write", "research", "review", "plan", "code"}
)

func (s Step) kind() string {
	if s.Kind == "" {
		return "agent"
	}
	return s.Kind
}

func (s Step) title() string {
	if s.Title != "" {
		return s.Title
	}
	return s.ID
}

// onFail: a step whose answer the human reviews waits for the human when it
// fails, so one broken stage does not end a project.
func (s Step) onFail() string {
	switch {
	case s.OnFail != "":
		return s.OnFail
	case s.Review:
		return "wait"
	}
	return "stop"
}

func (d Definition) jobs(c Config) int {
	n := d.MaxJobs
	if n == 0 {
		n = defaultJobs
	}
	return min(n, c.Limits.MaxJobs)
}

// after names the steps that step i of a block waits for.
func after(steps []Step, i int) []string {
	if steps[i].After != nil {
		return *steps[i].After
	}
	if i == 0 {
		return nil
	}
	return []string{steps[i-1].ID}
}

// parseDefinition reads and checks a definition; unknown fields are errors,
// so a typo never changes what a workflow does without a word.
func parseDefinition(raw []byte) (Definition, error) {
	var d Definition
	if len(raw) > maxDefinition {
		return d, fail("invalid", "a definition is at most %d KiB", maxDefinition>>10)
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&d); err != nil {
		return d, fail("invalid", "the definition is not valid JSON for a workflow: %v", err)
	}
	if problems := d.check(); len(problems) > 0 {
		return d, fail("invalid", "%s", strings.Join(problems, "\n"))
	}
	return d, nil
}

type checker struct {
	problems []string
	inputs   map[string]bool
	where    map[string][]string // step id → the containers around it
	kind     map[string]string
	seen     map[string]bool // steps checked so far: what a later step may name
	count    int
}

func (c *checker) no(format string, a ...any) {
	if len(c.problems) < 20 {
		c.problems = append(c.problems, fmt.Sprintf(format, a...))
	}
}

func (d *Definition) check() []string {
	c := &checker{inputs: map[string]bool{}, where: map[string][]string{}, kind: map[string]string{}, seen: map[string]bool{}}
	if !nameRE.MatchString(d.Name) || len(d.Name) > 64 {
		c.no("name: %q must be lower-case words joined by hyphens, at most 64 characters", d.Name)
	}
	c.text("title", d.Title, 200, true)
	c.text("description", d.Description, 2000, false)
	c.text("when", d.When, 1000, false)
	if d.MaxJobs < 0 || d.MaxJobs > 1000 {
		c.no("max_jobs must be 1 to 1000")
	}
	c.word("agents text", d.Agents.Text)
	c.word("agents full", d.Agents.Full)
	if len(d.Inputs) > 50 {
		c.no("inputs: at most 50")
	}
	for i, in := range d.Inputs {
		c.input(i, in)
	}
	if len(d.Steps) == 0 {
		c.no("steps: a workflow needs at least one")
	}
	c.collect(d.Steps, nil)
	c.block(d.Steps, nil)
	c.text("output", d.Output, 20000, false)
	c.refs("output", d.Output, nil)
	if d.Project != nil && d.Project.Coordinator != nil {
		co := d.Project.Coordinator
		c.word("coordinator agent", co.Agent)
		c.word("coordinator model", co.Model)
		c.word("coordinator effort", co.Effort)
		c.text("coordinator prompt", co.Prompt, 4000, false)
		c.refs("coordinator prompt", co.Prompt, nil)
	}
	return c.problems
}

func (c *checker) text(key, s string, most int, needed bool) {
	switch {
	case needed && strings.TrimSpace(s) == "":
		c.no("%s: missing", key)
	case len(s) > most:
		c.no("%s: longer than %d bytes", key, most)
	case !utf8.ValidString(s) || strings.ContainsRune(s, 0):
		c.no("%s: not plain UTF-8 text", key)
	}
}

func (c *checker) word(key, s string) {
	if s != "" && !agentRE.MatchString(s) {
		c.no("%s: %q is not a plain name", key, s)
	}
}

func (c *checker) oneOf(key, s string, list ...string) {
	if s != "" && !slices.Contains(list, s) {
		c.no("%s: %q must be one of %s", key, s, strings.Join(list, ", "))
	}
}

func (c *checker) input(i int, in Input) {
	key := fmt.Sprintf("inputs[%d]", i)
	switch {
	case !inputRE.MatchString(in.Name):
		c.no("%s: the name %q may hold letters, digits, spaces and _()/-, at most 80", key, in.Name)
	case c.inputs[in.Name]:
		c.no("%s: %s is there twice", key, in.Name)
	case slices.Contains(reserved, in.Name):
		c.no("%s: %s is a reserved name", key, in.Name)
	}
	c.inputs[in.Name] = true
	c.oneOf(key+" type", in.Type, "line", "text", "number", "yesno", "choice")
	c.text(key+" label", in.Label, 200, false)
	if in.Type == "choice" && len(in.Choices) == 0 {
		c.no("%s: a choice needs choices", key)
	}
	if err := in.fits(in.Default); err != nil {
		c.no("%s default: %v", key, err)
	}
}

// fits checks one value of an input; "" means not filled in.
func (in Input) fits(v string) error {
	most := 500
	if in.Type == "text" {
		most = 8000
	}
	switch {
	case v == "":
		return nil
	case len(v) > most:
		return fail("invalid", "%s: longer than %d bytes", in.Name, most)
	case !utf8.ValidString(v) || strings.ContainsRune(v, 0):
		return fail("invalid", "%s: not plain UTF-8 text", in.Name)
	case in.Type != "text" && strings.ContainsAny(v, "\r\n"):
		return fail("invalid", "%s: one line only", in.Name)
	case in.Type == "choice" && !slices.Contains(in.Choices, v):
		return fail("invalid", "%s: %q is not one of the choices", in.Name, v)
	case in.Type == "yesno" && v != "yes" && v != "no":
		return fail("invalid", "%s: yes or no", in.Name)
	case in.Type == "number":
		if _, err := strconv.ParseFloat(v, 64); err != nil {
			return fail("invalid", "%s: %q is not a number", in.Name, v)
		}
	}
	return nil
}

func (c *checker) collect(steps []Step, around []string) {
	if len(around) > maxDepth {
		c.no("steps nest deeper than %d", maxDepth)
		return
	}
	for _, s := range steps {
		c.count++
		if c.count == maxSteps+1 {
			c.no("steps: at most %d", maxSteps)
		}
		switch {
		case !stepRE.MatchString(s.ID):
			c.no("step id %q: lower-case letters, digits, _ and -, at most 32", s.ID)
		case c.kind[s.ID] != "":
			c.no("step id %s is there twice", s.ID)
		case c.inputs[s.ID] || slices.Contains(reserved, s.ID):
			c.no("step id %s is already the name of an input or reserved", s.ID)
		}
		c.kind[s.ID], c.where[s.ID] = s.kind(), around
		c.collect(s.Steps, append(slices.Clone(around), s.ID))
	}
}

func (c *checker) block(steps []Step, around []string) {
	if len(around) > maxDepth {
		return // said already
	}
	here := map[string]bool{}
	for i, s := range steps {
		key := "step " + s.ID
		c.oneOf(key+" kind", s.Kind, kinds...)
		c.text(key+" title", s.Title, 200, false)
		c.text(key+" section", s.Section, 60, false)
		for _, a := range after(steps, i) {
			if !here[a] {
				c.no("%s: after names %q, which is not an earlier step of the same block", key, a)
			}
		}
		here[s.ID] = true
		c.cond(key+" when", s.When, around)
		c.fields(key, s)
		inside := append(slices.Clone(around), s.ID)
		switch s.kind() {
		case "agent":
			c.agent(key, s, around)
		case "gate":
			c.text(key+" message", s.Message, 8000, true)
			c.refs(key+" message", s.Message, around)
		case "check":
			if (s.Condition == nil) == (s.Assert == nil) {
				c.no("%s: a check needs a condition or an assert, one of them", key)
			}
			c.assert(key+" assert", s.Assert, around)
			c.cond(key+" condition", s.Condition, around)
			c.oneOf(key+" on_fail", s.OnFail, "stop", "continue", "wait")
		case "loop":
			if s.Max < 1 || s.Max > maxLoop {
				c.no("%s: a loop needs max, 1 to %d", key, maxLoop)
			}
			c.oneOf(key+" on_exhausted", s.OnExhausted, "fail", "continue")
		case "foreach":
			if s.Max < 1 || s.Max > maxItems {
				c.no("%s: a foreach needs max, 1 to %d", key, maxItems)
			}
			if s.Parallel < 0 || s.Parallel > 8 {
				c.no("%s: parallel must be 1 to 8", key)
			}
			c.text(key+" items", s.Items, 2000, true)
			c.refs(key+" items", s.Items, around)
		}
		if k := s.kind(); k == "loop" || k == "foreach" {
			if len(s.Steps) == 0 {
				c.no("%s: a %s needs steps", key, k)
			}
			c.block(s.Steps, inside)
			c.cond(key+" until", s.Until, inside)
		}
		c.seen[s.ID] = true
	}
}

// fields refuses a field its kind of step does not read.
func (c *checker) fields(key string, s Step) {
	used := map[string]bool{
		"prompt": s.Prompt != "", "skill": s.Skill != "", "test": s.Test != "", "needs": s.Needs != "", "agent": s.Agent != "", "model": s.Model != "",
		"effort": s.Effort != "", "role": s.Role != "", "complexity": s.Complexity != 0, "output": s.Output != "", "retries": s.Retries != 0,
		"start": s.Start != "", "review": s.Review, "tools": s.Tools != "", "keep_session": s.Keep, "on_fail": s.OnFail != "", "message": s.Message != "", "condition": s.Condition != nil, "assert": s.Assert != nil,
		"until": s.Until != nil, "max": s.Max != 0, "on_exhausted": s.OnExhausted != "", "items": s.Items != "", "parallel": s.Parallel != 0, "steps": s.Steps != nil,
	}
	reads, known := map[string][]string{
		"agent": {"prompt", "skill", "test", "needs", "agent", "model", "effort", "role", "complexity", "output", "retries", "start", "review", "on_fail", "tools", "keep_session"},
		"gate":  {"message"}, "check": {"condition", "assert", "on_fail"}, "loop": {"until", "max", "on_exhausted", "steps"}, "foreach": {"items", "max", "parallel", "steps"},
	}[s.kind()]
	var odd []string
	for f, on := range used {
		if on && !slices.Contains(reads, f) {
			odd = append(odd, f)
		}
	}
	slices.Sort(odd)
	if known && len(odd) > 0 {
		c.no("%s: a %s step does not use %s", key, s.kind(), strings.Join(odd, ", "))
	}
}

func (c *checker) agent(key string, s Step, around []string) {
	c.text(key+" prompt", s.Prompt, 20000, true)
	c.text(key+" test", s.Test, 2000, false)
	c.refs(key+" prompt", s.Prompt, around)
	c.refs(key+" test", s.Test, around)
	c.text(key+" skill", s.Skill, 100, false)
	if strings.ContainsAny(s.Skill, "\r\n") {
		c.no("%s skill: one line only", key)
	}
	c.oneOf(key+" needs", s.Needs, "none", "read", "full")
	c.oneOf(key+" role", s.Role, roles...)
	c.oneOf(key+" output", s.Output, "text", "json", "yesno")
	c.oneOf(key+" start", s.Start, "auto", "manual")
	c.oneOf(key+" on_fail", s.OnFail, "stop", "continue", "wait")
	c.word(key+" agent", s.Agent)
	c.word(key+" model", s.Model)
	c.word(key+" effort", s.Effort)
	if s.Tools != "" && (!nameRE.MatchString(s.Tools) || len(s.Tools) > 64) {
		c.no("%s tools: %q is not the name of a set (lower-case words joined by hyphens)", key, s.Tools)
	}
	if s.Complexity < 0 || s.Complexity > 5 {
		c.no("%s: complexity must be 1 to 5", key)
	}
	if s.Retries < 0 || s.Retries > maxRetries {
		c.no("%s: retries must be 0 to %d", key, maxRetries)
	}
}

func (c *checker) assert(key string, a *Assert, around []string) {
	if a == nil {
		return
	}
	if a.Name != "" {
		if *a != (Assert{Name: a.Name}) {
			c.no("%s: a named assertion takes no other field", key)
		}
		if !nameRE.MatchString(a.Name) || len(a.Name) > 64 {
			c.no("%s: %q is not the name of an assertion (lower-case words joined by hyphens)", key, a.Name)
		}
		return
	}
	if !slices.Contains(asserts, a.Kind) {
		c.no("%s: give the name of an assertion, or a kind: %s", key, strings.Join(asserts, ", "))
	}
	c.text(key+" path", a.Path, 1000, a.Kind == "file" || a.Kind == "json")
	c.text(key+" matches", a.Matches, 1000, false)
	c.text(key+" since", a.Since, 200, false)
	c.refs(key+" path", a.Path, around)
	c.refs(key+" since", a.Since, around)
	if _, err := regexp.Compile(a.Matches); err != nil {
		c.no("%s matches: %v", key, err)
	}
}

func (c *checker) cond(key string, x *Cond, around []string) {
	if x == nil {
		return
	}
	joined := 0
	for _, list := range [][]Cond{x.All, x.Any} {
		if len(list) > 0 {
			joined++
		}
		for i := range list {
			c.cond(key, &list[i], around)
		}
	}
	if joined > 0 {
		if joined > 1 || x.Op != "" || x.Left != "" || x.Right != "" {
			c.no("%s: use one of all, any or a comparison", key)
		}
		return
	}
	if !slices.Contains(ops, x.Op) {
		c.no("%s: op %q must be one of %s", key, x.Op, strings.Join(ops, ", "))
	}
	c.refs(key, x.Left, around)
	if x.Op != "matches" {
		c.refs(key, x.Right, around)
	} else if _, err := regexp.Compile(x.Right); err != nil {
		c.no("%s: %v", key, err)
	}
}

// refs checks every {{name}} of a text: an input, a step, or run, loop, item.
func (c *checker) refs(key, text string, around []string) {
	for _, m := range refRE.FindAllStringSubmatch(text, -1) {
		path, filter := splitRef(m[1])
		head, rest, _ := strings.Cut(path, ".")
		if name, _, _ := strings.Cut(filter, ":"); !slices.Contains([]string{"", "raw", "note", "default"}, name) {
			c.no("%s: {{%s}}: no filter %q (raw, note, default:TEXT)", key, m[1], name)
		}
		switch {
		case c.inputs[path]:
		case head == "run":
			if !slices.Contains(runFields, rest) {
				c.no("%s: {{%s}}: run has %s", key, m[1], strings.Join(runFields, ", "))
			}
		case path == "loop.n":
			if len(around) == 0 {
				c.no("%s: {{loop.n}} outside of a loop", key)
			}
		case head == "item":
			if !slices.ContainsFunc(around, func(id string) bool { return c.kind[id] == "foreach" }) {
				c.no("%s: {{item}} outside of a foreach", key)
			}
		case c.kind[head] != "":
			// Inside a loop a step may name a later one: its answer of the round before.
			inLoop := slices.ContainsFunc(around, func(id string) bool { return c.kind[id] == "loop" && slices.Contains(c.where[head], id) })
			if !c.seen[head] && !inLoop {
				c.no("%s: {{%s}} names a step that comes later", key, m[1])
			}
		default:
			c.no("%s: {{%s}} is neither an input nor a step", key, m[1])
		}
	}
}

func splitRef(ref string) (path, filter string) {
	path, filter, _ = strings.Cut(ref, "|")
	return strings.TrimSpace(path), strings.TrimSpace(filter)
}

// find answers the step at a run path like "fix/2/review".
func (d Definition) find(path string) *Step {
	steps, parts := d.Steps, strings.Split(path, "/")
	for i := 0; i < len(parts); i += 2 {
		k := slices.IndexFunc(steps, func(s Step) bool { return s.ID == parts[i] })
		if k < 0 {
			return nil
		}
		if i == len(parts)-1 {
			return &steps[k]
		}
		steps = steps[k].Steps
	}
	return nil
}

// needsDir reports whether a step works in the run's directory.
func needsDir(steps []Step) bool {
	return slices.ContainsFunc(steps, func(s Step) bool { return s.Needs == "full" || needsDir(s.Steps) })
}
