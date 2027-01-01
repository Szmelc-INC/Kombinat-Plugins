package wf

import (
	"fmt"
	"strings"
	"testing"
)

const two = `{"op":"create","start":true,"definition":{"name":"w","title":"W","steps":[{"id":"a","prompt":"p","review":true},{"id":"b","prompt":"q"}]}}`

func (v runView) step(path string) stepView {
	for _, s := range v.Steps {
		if s.Path == path {
			return s
		}
	}
	return stepView{}
}

// messages puts messages into the box of the last job.
func (g *rig) messages(pairs ...string) {
	var ms []map[string]string
	for i := 0; i < len(pairs); i += 2 {
		ms = append(ms, map[string]string{"text": pairs[i], "state": pairs[i+1]})
	}
	g.f.jobs[len(g.f.jobs)-1]["messages"] = ms
}

func TestTellAStepThatWaits(t *testing.T) {
	state := "running"
	g := newRig(t, func(int, string, string) (string, string) { return state, "ok" })
	id := g.ask(two).ID
	g.turns(2)
	g.ask(`{"op":"tell","id":1,"step":"b","note":"use larch"}`)
	if s := g.want(id, "running", "a=running", "b=pending").step("b"); len(s.Said) != 1 || s.Said[0].Token != "" {
		t.Fatalf("a message to a step to come: %+v", s.Said)
	}
	// A job that was sent keeps its own messages.
	if _, err := g.try(`{"op":"tell","id":1,"step":"a","note":"x"}`); codeOf(err) != "conflict" {
		t.Fatalf("a working step: %v", err)
	}
	// Stopped by a limit it waits again, and both a message it had and a new one go along.
	g.messages("had it", "read", "had it not", "unread")
	g.limit(soon(7200))
	g.restart()
	g.turns(2)
	g.ask(`{"op":"tell","id":1,"step":"a","note":"while you waited"}`)
	g.want(id, "running", "a=ready")
	state = "done"
	g.reset(id)
	g.turns(3)
	v := g.want(id, "running", "a=review")
	for _, w := range []string{"had it", "had it not", "while you waited"} {
		if strings.Count(g.f.prompts[1], wrote+w+"\n")+strings.Count(g.f.prompts[1], wrote+w) == 0 {
			t.Fatalf("the next job never heard %q: %s", w, g.f.prompts[1])
		}
	}
	if s := v.step("a"); s.Said[0].Token == "" || len(s.Tries) != 2 || s.Tries[0].State != "limit" || s.Tries[1].Job != 2 {
		t.Fatalf("after its start: %+v %+v", s.Said, s.Tries)
	}
	if strings.Contains(strings.Join(g.f.prompts, ""), "larch") {
		t.Fatal("another step got the message")
	}
	g.ask(`{"op":"approve","id":1,"step":"a"}`)
	g.turns(3)
	if g.want(id, "done"); !strings.Contains(g.f.prompts[2], wrote+"use larch") || len(g.f.jobs) != 3 {
		t.Fatalf("its own step: %s", g.f.prompts[2])
	}
	if _, err := g.try(`{"op":"tell","id":1,"step":"b","note":"x"}`); codeOf(err) != "conflict" {
		t.Fatalf("a run that ended: %v", err)
	}
}

func TestUnreadMessagesWaitForTheReview(t *testing.T) {
	g := newRig(t, func(int, string, string) (string, string) { return "running", "ok" })
	id := g.ask(two).ID
	g.turns(2)
	g.messages("read one", "read", "too late", "unread", "said again", "unread")
	g.f.jobs[0]["state"] = "done"
	g.restart()
	g.turns(2)
	if s := g.want(id, "running", "a=review").step("a"); strings.Join(s.Unread, "|") != "too late|said again" {
		t.Fatalf("unread: %q", s.Unread)
	}
	g.ask(`{"op":"reject","id":1,"step":"a","note":"redder; said again"}`)
	g.turns(2)
	p := g.f.prompts[1]
	if !strings.Contains(p, "word for word: redder") || !strings.Contains(p, "word for word: too late") || strings.Count(p, "said again") != 1 || strings.Contains(p, "read one") {
		t.Fatalf("the remarks: %s", p)
	}
	if s := g.want(id, "running", "a=running").step("a"); len(s.Unread) != 0 {
		t.Fatal("told twice")
	}
}

func TestARefusedJobLeavesTheMessage(t *testing.T) {
	g := newRig(t, func(int, string, string) (string, string) { return "done", "ok" })
	g.f.refuse = func([]string) string { return "queue.max_active is 1" }
	id := g.ask(two).ID
	g.ask(`{"op":"tell","id":1,"step":"a","note":"later"}`)
	g.turns(2)
	if s := g.want(id, "running", "a=ready").step("a"); s.Said[0].Token != "" {
		t.Fatal("told to nobody")
	}
	g.f.refuse = nil
	g.reset(id)
	g.turns(2)
	if g.want(id, "running", "a=review"); !strings.Contains(g.f.prompts[0], "later") {
		t.Fatal("the message was lost")
	}
}

func TestOnlyTheHumanTells(t *testing.T) {
	g := newRig(t, func(int, string, string) (string, string) { return "running", "ok" })
	g.ask(two)
	tell := func(note string) error {
		_, err := g.try(fmt.Sprintf(`{"op":"tell","id":1,"step":"b","note":%s}`, quote(note)))
		return err
	}
	for _, who := range []string{"cli", "api", "module:worker"} {
		t.Setenv("KOMBINAT_ACTOR", who)
		if err := tell("x"); codeOf(err) != "forbidden" {
			t.Fatalf("%s wrote: %v", who, err)
		}
	}
	t.Setenv("KOMBINAT_ACTOR", "web")
	if err := tell(" "); codeOf(err) != "invalid" {
		t.Fatalf("empty: %v", err)
	}
	if err := tell(strings.Repeat("x", 5000)); codeOf(err) != "invalid" {
		t.Fatalf("too long: %v", err)
	}
	if err := tell("x"); err != nil {
		t.Fatal(err)
	}
	t.Setenv("KOMBINAT_ACTOR", "module:worker")
	if s := g.want(1, "running").step("b"); len(s.Said) != 0 {
		t.Fatal("others read the human's words")
	}
}
