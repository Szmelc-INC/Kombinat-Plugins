package wf

import (
	"os"
	"slices"
	"strings"
)

// What the human writes to the agent of one step. A step that waits keeps it here and tells its
// next job together with the order. A job that was asked for keeps its own messages (the worker's
// tell), and here they are only taken over when it ends: nothing the human wrote is lost.

// Said is one message to a step that waited.
type Said struct {
	At    string `json:"at"`
	Text  string `json:"text"`
	Token string `json:"token,omitempty"` // of the job whose order holds it, "" = none yet
}

// message is one message in the box of a job, as the worker shows it.
type message struct {
	Text  string `json:"text"`
	State string `json:"state"` // sent, read or unread
}

// Try is one job of a step that ended.
type Try struct {
	Job   int64  `json:"job"` // the worker's
	Agent string `json:"agent,omitempty"`
	State string `json:"state"` // done, failed, limit or cancelled
	At    string `json:"at"`
}

const (
	maxSaid  = 20
	maxTries = 50
	wrote    = "The human wrote to the agent of this step, word for word: "
)

// tells reports whether the caller may write to an agent. An agent with a shell acts as cli, so
// the list is shorter than that of the human's other decisions.
func (c Config) tells() bool {
	a := os.Getenv("KOMBINAT_ACTOR")
	return a == "" || slices.Contains(c.Gates.TellActors, a)
}

// say keeps a message for a step whose job is still to come.
func (r *Run) say(c Config, q *request) error {
	step, st := r.Definition.find(q.Step), r.Steps[q.Step]
	switch {
	case !c.tells():
		return fail("forbidden", "actor %s may not write to an agent (gates.tell_actors)", actor())
	case q.Note == "":
		return fail("invalid", "note: the message is empty")
	case !r.active():
		return fail("conflict", "run %d is %s", r.ID, r.Status)
	case step == nil:
		return fail("not_found", "no step %s", line(q.Step, 80))
	case step.kind() != "agent":
		return fail("invalid", "step %s has no agent of its own", q.Step)
	}
	if st == nil {
		st = &StepState{}
		r.Steps[q.Step] = st
	}
	if st.Job != nil || !slices.Contains([]string{"", stReady, stStart}, st.Status) {
		return fail("conflict", "step %s does not wait for its start: a job that was sent takes its own messages (worker tell)", q.Step)
	}
	// The order must still fit the worker beside it.
	waiting, size := 0, len(q.Note)
	for _, x := range st.Said {
		if x.Token == "" {
			waiting, size = waiting+1, size+len(x.Text)
		}
	}
	if waiting >= maxSaid || size > c.Limits.PromptMaxBytes/3 {
		return fail("invalid", "too much for one order: the messages to a step that waits may have %d bytes together, and there may be %d", c.Limits.PromptMaxBytes/3, maxSaid)
	}
	st.Said = append(st.Said, Said{At: now(), Text: q.Note})
	st.Remarks = strings.TrimSpace(st.Remarks + "\n" + wrote + q.Note)
	r.decide(q.Step, "note", q.Note)
	return nil
}

// told ties the waiting messages to the job whose order holds them; untold lets them wait again.
func (st *StepState) told(token string) {
	for i := range st.Said {
		if st.Said[i].Token == "" {
			st.Said[i].Token = token
		}
	}
}

func (st *StepState) untold() {
	for i := range st.Said {
		if st.Job != nil && st.Said[i].Token == st.Job.Token {
			st.Said[i].Token = ""
		}
	}
}

// fresh: the human has written to a step that never ran, which is no repeat they wait for.
func (st *StepState) fresh() bool {
	return st.Remarks == "" || (len(st.Said) > 0 && st.Report == "")
}

// ended notes a job that is over, and the human's messages to it among their decisions.
func (r *Run) note(p string, st *StepState, v jobView) {
	id, state := v.ID, v.State
	if v.Job != 0 {
		id = v.Job
	}
	if v.Limit {
		state = "limit"
	}
	st.Tries = append(st.Tries, Try{id, st.Job.Agent, state, now()})
	if n := len(st.Tries) - maxTries; n > 0 {
		st.Tries = st.Tries[n:]
	}
	for _, m := range v.Messages {
		r.decide(p, "note", m.Text)
	}
}

// carry gives the messages of a job that did not finish to the next one: all of them, or only
// those it never read when the next one goes on with its conversation.
func (st *StepState) carry(c Config, ms []message, goesOn bool) {
	var texts []string
	for _, m := range ms {
		if !goesOn || m.State != "read" {
			texts = append(texts, wrote+m.Text)
		}
	}
	if len(texts) > 0 {
		st.Remarks = strings.TrimSpace(st.Remarks + "\n" + cut(strings.Join(texts, "\n"), c.Limits.PromptMaxBytes/3))
	}
}

func unread(ms []message) (out []string) {
	for _, m := range ms {
		if m.State != "read" {
			out = append(out, m.Text)
		}
	}
	return out
}

// withUnread adds what the agent never read to remarks that do not say it already.
func (st *StepState) withUnread(remarks string) string {
	for _, text := range st.Unread {
		if !strings.Contains(remarks, text) {
			remarks += "\nThey wrote this while you worked, and you did not get it, word for word: " + text
		}
	}
	return remarks
}
