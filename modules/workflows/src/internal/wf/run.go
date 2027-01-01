package wf

import (
	"encoding/json"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// Run is one live or finished run. It holds a copy of its definition, so a
// later change in the library never changes what was started.
type Run struct {
	ID         int64                 `json:"id"`
	Title      string                `json:"title"`
	Definition Definition            `json:"definition"`
	Inputs     map[string]string     `json:"inputs"`
	Agents     Agents                `json:"agents,omitzero"` // chosen for this run, over the definition's
	Dir        string                `json:"dir,omitempty"`
	Papers     string                `json:"papers,omitempty"`      // the project's papers, relative to PapersRoot
	PapersRoot string                `json:"papers_root,omitempty"` // Dir, or a folder in KOMBINAT_DATA
	Status     string                `json:"status"`
	Error      string                `json:"error,omitempty"`
	CreatedBy  string                `json:"created_by"`
	Created    string                `json:"created_at"`
	Started    string                `json:"started_at,omitempty"`
	Finished   string                `json:"finished_at,omitempty"`
	Changed    string                `json:"changed_at"`
	Jobs       int                   `json:"jobs"`   // agent jobs sent so far
	Budget     int                   `json:"budget"` // agent jobs allowed until the human allows more
	Output     string                `json:"output,omitempty"`
	Steps      map[string]*StepState `json:"steps"` // by path, "fix/2/review" = step review in round 2 of fix
	Decisions  []Decision            `json:"decisions,omitempty"`
	Coord      *CoordState           `json:"coordinator,omitempty"`
	Cancels    []*Job                `json:"cancels,omitempty"` // jobs to take back
	PapersSum  string                `json:"papers_sum,omitempty"`
	PapersErr  string                `json:"papers_error,omitempty"`
	Stamp      *RunStamp             `json:"stamp,omitempty"`   // the one approval of its jobs, nil = not asked for
	Asking     bool                  `json:"asking,omitempty"`  // a question about it is on its way
	Unstamp    int                   `json:"unstamp,omitempty"` // not 0: the worker has yet to hear that it is over
}

// Run states. draft waits for the human; paused starts nothing new.
const (
	runDraft, runRunning, runPaused     = "draft", "running", "paused"
	runDone, runFailed, runStopped      = "done", "failed", "stopped"
	stStart, stReady, stSending         = "start", "ready", "sending"
	stRunning, stReview, stGate, stDone = "running", "review", "gate", "done"
	stFailed, stSkipped, stCancelled    = "failed", "skipped", "cancelled"
	stChecking                          = "checking" // asked of the assertions module
)

// StepState is one execution of one step.
type StepState struct {
	Status   string   `json:"status"`
	Round    int      `json:"round,omitempty"`   // times the agent was asked, or the round of a loop
	Attempt  int      `json:"attempt,omitempty"` // technical retries in this round
	Items    []any    `json:"items,omitempty"`   // of a foreach
	Job      *Job     `json:"job,omitempty"`
	Probe    string   `json:"probe,omitempty"`   // of a checking step: tells its answer from one that came too late
	Value    any      `json:"value,omitempty"`   // the answer as later steps read it
	Report   string   `json:"report,omitempty"`  // the answer, or a gate's message, as text
	Note     string   `json:"note,omitempty"`    // the human's words on the last decision
	Remarks  string   `json:"remarks,omitempty"` // what the next round is told
	Error    string   `json:"error,omitempty"`
	NotUntil string   `json:"not_until,omitempty"` // a refused start is tried again then
	Limited  int      `json:"limited,omitempty"`   // usage limits in a row that stopped it
	Started  string   `json:"started_at,omitempty"`
	Finished string   `json:"finished_at,omitempty"`
	By       string   `json:"agent,omitempty"`  // who answered last
	Said     []Said   `json:"said,omitempty"`   // what the human wrote while it waited
	Unread   []string `json:"unread,omitempty"` // what they wrote to its last job and the agent never read
	Tries    []Try    `json:"tries,omitempty"`  // its jobs that ended, oldest first
	Talk     *Talk    `json:"talk,omitempty"`   // the conversation the next round goes on with
	Whole    bool     `json:"whole,omitempty"`  // what the step reads has changed: tell all of it again
}

func (s *StepState) final() bool { return s != nil && (s.Status == stDone || s.Status == stSkipped) }

// Talk is a kept conversation: the last job of it that ended well.
type Talk struct {
	Module string `json:"module"`
	ID     int64  `json:"id"`
}

// Job is a job at the worker, or a dispatch at the dispatcher.
type Job struct {
	Module   string `json:"module"`
	Token    string `json:"token"` // in the job's title: finds the job again after a crash
	ID       int64  `json:"id,omitempty"`
	State    string `json:"state,omitempty"`
	Agent    string `json:"agent,omitempty"`
	Worker   int64  `json:"worker_job,omitempty"`
	Approval int64  `json:"approval,omitempty"`
	Stamp    int64  `json:"covered_by,omitempty"` // the approval of the whole run it is sent under
	From     int64  `json:"continues,omitempty"`  // the job whose conversation it goes on with
	Why      string `json:"why,omitempty"`        // why it still waits, in the module's words
}

// Decision is something the human said, kept word for word.
type Decision struct {
	At    string `json:"at"`
	Where string `json:"where"`
	What  string `json:"what"` // approved, rejected, reopened or note
	Text  string `json:"text"`
}

// CoordState is the coordinator between its turns.
type CoordState struct {
	Queue []News    `json:"queue,omitempty"` // what it has not been told
	Told  []News    `json:"told,omitempty"`  // what its running turn was told
	Held  bool      `json:"held,omitempty"`  // its last turn failed; the next news wakes it
	Notes string    `json:"notes,omitempty"`
	Word  string    `json:"word,omitempty"` // its last word for the human
	At    string    `json:"at,omitempty"`
	Turn  StepState `json:"turn"`
}

// News is one thing the coordinator is told.
type News struct {
	Text string `json:"text"`
	Step string `json:"step,omitempty"`
}

func (c *CoordState) busy() bool {
	return c != nil && (c.Turn.Job != nil || (len(c.Queue) > 0 && !c.Held))
}

func now() string { return time.Now().UTC().Format(time.RFC3339) }

func (r *Run) active() bool { return r.Status == runRunning || r.Status == runPaused }

func (r *Run) ended() bool {
	return slices.Contains([]string{runDone, runFailed, runStopped}, r.Status)
}

func (r *Run) tell(step, text string) {
	if r.Coord != nil {
		r.Coord.Queue = append(r.Coord.Queue, News{text, step})
		r.Coord.Held = false
	}
}

func (r *Run) decide(where, what, text string) {
	if text != "" {
		r.Decisions = append(r.Decisions, Decision{now(), where, what, text})
	}
}

// ---- the values that steps read ----------------------------------------------------

// around answers the containers of a step, outermost first.
func around(steps []Step, id string) ([]*Step, bool) {
	for i := range steps {
		if steps[i].ID == id {
			return nil, true
		}
		if in, ok := around(steps[i].Steps, id); ok {
			return append([]*Step{&steps[i]}, in...), true
		}
	}
	return nil, false
}

// rounds reads a prefix like "fix/2/" into container → round.
func rounds(prefix string) map[string]int {
	out, parts := map[string]int{}, strings.Split(strings.TrimSuffix(prefix, "/"), "/")
	for i := 0; i+1 < len(parts); i += 2 {
		out[parts[i]], _ = strconv.Atoi(parts[i+1])
	}
	return out
}

// states answers what a step id means at a place: its state in the same round,
// else in the round before or the latest one of a loop, or all of them for a
// foreach (many = true).
func (r *Run) states(id, prefix string) (list []*StepState, many bool) {
	boxes, ok := around(r.Definition.Steps, id)
	if !ok {
		return nil, false
	}
	at := rounds(prefix)
	paths, inside := []string{""}, true
	for _, b := range boxes {
		n, here := at[b.ID]
		inside = inside && here
		var next []string
		for _, p := range paths {
			box := r.Steps[p+b.ID]
			switch {
			case inside && b.kind() == "loop":
				if prev := p + b.ID + "/" + strconv.Itoa(n-1) + "/"; !r.has(p+b.ID+"/"+strconv.Itoa(n)+"/", id) && n > 1 {
					next = append(next, prev)
				} else {
					next = append(next, p+b.ID+"/"+strconv.Itoa(n)+"/")
				}
			case inside:
				next = append(next, p+b.ID+"/"+strconv.Itoa(n)+"/")
			case box == nil:
			case b.kind() == "loop":
				next = append(next, p+b.ID+"/"+strconv.Itoa(max(1, box.Round))+"/")
			default:
				many = true
				for k := range box.Items {
					next = append(next, p+b.ID+"/"+strconv.Itoa(k+1)+"/")
				}
			}
		}
		paths = next
	}
	for _, p := range paths {
		if st := r.Steps[p+id]; st != nil {
			list = append(list, st)
		}
	}
	return list, many
}

// has reports whether a step has an answer somewhere under a prefix.
func (r *Run) has(prefix, id string) bool {
	for p, st := range r.Steps {
		if strings.HasPrefix(p, prefix) && (p == prefix+id || strings.HasSuffix(p, "/"+id)) && st.Value != nil {
			return true
		}
	}
	return false
}

type value struct {
	v     any
	agent bool // an agent wrote it: data in a prompt
	from  string
}

func (r *Run) lookup(ref, prefix string) value {
	path, filter := splitRef(ref)
	if s, ok := r.Inputs[path]; ok {
		return value{v: s}
	}
	head, rest, _ := strings.Cut(path, ".")
	switch head {
	case "run":
		return value{v: map[string]string{"id": strconv.FormatInt(r.ID, 10), "title": r.Title, "dir": r.Dir, "papers": r.Papers, "started": r.Started}[rest]}
	case "loop", "item":
		parts := strings.Split(strings.TrimSuffix(prefix, "/"), "/")
		for i := len(parts) - 2; i >= 0; i -= 2 {
			n, _ := strconv.Atoi(parts[i+1])
			if head == "loop" {
				return value{v: n}
			}
			if box := r.Steps[strings.Join(parts[:i+1], "/")]; box != nil && n >= 1 && n <= len(box.Items) {
				return value{v: field(box.Items[n-1], rest), agent: true, from: "item"}
			}
		}
		return value{}
	}
	list, many := r.states(head, prefix)
	if filter == "note" {
		if len(list) == 0 {
			return value{}
		}
		return value{v: list[len(list)-1].Note}
	}
	if many {
		all := []any{}
		for _, st := range list {
			if v := field(st.Value, rest); v != nil {
				all = append(all, v)
			}
		}
		return value{all, true, head}
	}
	if len(list) == 0 {
		return value{}
	}
	return value{field(list[0].Value, rest), true, head}
}

// field walks into a JSON value: "steps", "issues.0.file".
func field(v any, path string) any {
	if path == "" {
		return v
	}
	key, rest, _ := strings.Cut(path, ".")
	switch x := v.(type) {
	case map[string]any:
		return field(x[key], rest)
	case []any:
		if n, err := strconv.Atoi(key); err == nil && n >= 0 && n < len(x) {
			return field(x[n], rest)
		}
	}
	return nil
}

func plain(v any) string {
	switch x := v.(type) {
	case nil:
		return ""
	case string:
		return x
	case bool:
		if x {
			return "yes"
		}
		return "no"
	case []any:
		// A list reads as one numbered part per item.
		var b strings.Builder
		for i, e := range x {
			if i > 0 {
				b.WriteString("\n")
			}
			b.WriteString(strconv.Itoa(i+1) + ". " + plain(e))
		}
		return b.String()
	}
	var b strings.Builder
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(v)
	return strings.TrimSpace(b.String())
}

// render fills the {{names}} of a text. In a prompt what agents wrote goes into
// a data frame, so a text that reads like an instruction stays data.
func (r *Run) render(text, prefix string, prompt bool, most int) string {
	return refRE.ReplaceAllStringFunc(text, func(m string) string {
		ref := refRE.FindStringSubmatch(m)[1]
		_, filter := splitRef(ref)
		v := r.lookup(ref, prefix)
		s := plain(v.v)
		if s == "" {
			def, _ := strings.CutPrefix(filter, "default:")
			if def == filter {
				return ""
			}
			return def
		}
		s = cut(s, most)
		if prompt && v.agent && filter != "raw" {
			return frame(v.from, s)
		}
		return s
	})
}

func frame(from, s string) string {
	return "\n<data from=\"" + from + "\">\n" + strings.ReplaceAll(s, "</data", "<\\/data") + "\n</data>\n"
}

// cut keeps the head and the tail of a long text.
func cut(s string, most int) string {
	if len(s) <= most {
		return s
	}
	const gap = "\n[… cut …]\n"
	head := (most - len(gap)) * 2 / 3
	tail := len(s) - (most - len(gap) - head)
	for head > 0 && !utf8.RuneStart(s[head]) {
		head--
	}
	for tail < len(s) && !utf8.RuneStart(s[tail]) {
		tail++
	}
	return s[:head] + gap + s[tail:]
}

// line makes one short line of a text: for titles, events and notices.
func line(s string, most int) string {
	s = strings.Join(strings.Fields(strings.Map(func(c rune) rune {
		if c < 0x20 || c == 0x7f || (c >= 0x202a && c <= 0x202e) || (c >= 0x2066 && c <= 0x2069) {
			return ' '
		}
		return c
	}, strings.ToValidUTF8(s, "?"))), " ")
	for len(s) > most {
		_, n := utf8.DecodeLastRuneInString(s)
		s = s[:len(s)-n]
	}
	return s
}

// walk visits the steps in their order, with every round begun so far.
func (r *Run) walk(fn func(s *Step, path string, depth int)) {
	var block func(steps []Step, prefix string, depth int)
	block = func(steps []Step, prefix string, depth int) {
		for i := range steps {
			s := &steps[i]
			p := prefix + s.ID
			fn(s, p, depth)
			st := r.Steps[p]
			if len(s.Steps) == 0 || st == nil {
				continue
			}
			n := st.Round
			if s.kind() == "foreach" {
				n = len(st.Items)
			}
			for k := 1; k <= n; k++ {
				block(s.Steps, p+"/"+strconv.Itoa(k)+"/", depth+1)
			}
		}
	}
	block(r.Definition.Steps, "", 0)
}

// paths lists the steps that have begun, in their order.
func (r *Run) paths() []string {
	var out []string
	r.walk(func(_ *Step, p string, _ int) {
		if r.Steps[p] != nil {
			out = append(out, p)
		}
	})
	return out
}
