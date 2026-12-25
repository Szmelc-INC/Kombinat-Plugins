package ak

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"
)

func TestPlaceOf(t *testing.T) {
	c, err := loadConfig()
	if err != nil {
		t.Fatal(err)
	}
	c.Sharing.Marked = []string{"odd-*", "both"}
	c.Sharing.Unmarked = []string{"paid", "both"}
	for _, x := range []struct {
		a    fleetAgent
		want string
	}{
		{fleetAgent{Name: "echo", Kind: "test", Source: "config"}, placeLocal},
		{fleetAgent{Name: "small", Kind: "local", Model: "small:4b", Source: "discovered"}, placeLocal},
		{fleetAgent{Name: "big", Kind: "local", Model: "big:120b-cloud", Source: "discovered"}, placeShared},
		{fleetAgent{Name: "coder", Kind: "harness", Source: "config"}, placeProvider},
		{fleetAgent{Name: "remote", Kind: "api", Source: "config"}, placeShared},
		{fleetAgent{Name: "new", Kind: "something", Source: "config"}, placeShared},
		{fleetAgent{Name: "gift", Kind: "local", Source: "module:other"}, placeShared},
		{fleetAgent{Name: "paid", Kind: "api", Source: "config"}, placeProvider},
		{fleetAgent{Name: "odd-one", Kind: "test", Source: "config"}, placeShared},
		{fleetAgent{Name: "both", Kind: "test", Source: "config"}, placeShared},
	} {
		if got := c.placeOf(x.a); got != x.want {
			t.Errorf("%s: %s, want %s", x.a.Name, got, x.want)
		}
	}
}

func TestConfigLimits(t *testing.T) {
	for _, bad := range []string{`{"wait":{"seconds":25}}`, `{"ask":{"max_agents":13}}`, `{"history":{"keep":0}}`, `{"sharing":{"marked":["["]}}`, `{"modules":{"worker":"ask"}}`, `[]`} {
		t.Setenv("KOMBINAT_CONFIG", bad)
		if _, err := loadConfig(); codeOf(err) != "config" {
			t.Errorf("%s: %v", bad, err)
		}
	}
}

func TestStatus(t *testing.T) {
	for states, want := range map[string]string{
		"done": allAnswered, "done done": allAnswered, "done failed": someFailed, "cancelled": someFailed,
		"failed running": stillWaiting, "done pending_approval": stillWaiting, "sending": stillWaiting, "queued": stillWaiting,
	} {
		q := &Question{}
		for _, s := range strings.Fields(states) {
			q.Answers = append(q.Answers, &Answer{State: s})
		}
		if got := q.status(); got != want {
			t.Errorf("%s: %s, want %s", states, got, want)
		}
	}
}

func TestParse(t *testing.T) {
	q, err := parse([]string{"ask", "--share", "--wait", "a,b", "why", "--not a flag"})
	if err != nil || !q.Share || q.wait != -1 || len(q.Agents) != 2 || q.Prompt != "why --not a flag" {
		t.Errorf("%+v %v", q, err)
	}
	for _, bad := range []string{"ask", "ask a", "ask --nope a b", "ask a b --wait", "ask a b --share", "show", "show x", "show 0", "wait 1 25", "wait 1 0", "answer 1", "list --limit 0", "list 3", "nope"} {
		if _, err := parse(strings.Fields(bad)); codeOf(err) != "invalid" {
			t.Errorf("%q: %v", bad, err)
		}
	}
}

func TestText(t *testing.T) {
	if got := printable("a\x1b[31mb\u202ec\td\n\xff"); got != "a[31mbc\td\n" {
		t.Errorf("%q", got)
	}
	if got, cut := head("ąą", 3); got != "ą" || !cut {
		t.Errorf("%q %v", got, cut)
	}
}

// The largest question there can be stays under the core's output limit.
func TestLargestAnswerFits(t *testing.T) {
	q := &Question{Prompt: strings.Repeat("\n", 60000)}
	for range 12 {
		q.Answers = append(q.Answers, &Answer{Agent: strings.Repeat("a", 64), State: stateDone, Text: strings.Repeat("\"", showBytes), Error: strings.Repeat("\"", 500)})
	}
	if doc, _ := document("show", map[string]any{"question": q}, nil); len(doc) >= 1<<20 {
		t.Errorf("%d bytes", len(doc))
	}
	if doc, _ := document("answer", map[string]any{"text": strings.Repeat("\"", keepBytes)}, nil); len(doc) >= 1<<20 {
		t.Errorf("%d bytes", len(doc))
	}
}

func TestHistory(t *testing.T) {
	t.Setenv("KOMBINAT_DATA", t.TempDir())
	s, err := newStore()
	if err != nil {
		t.Fatal(err)
	}
	add := func(state string) int64 {
		q := &Question{Created: now(), Answers: []*Answer{{Agent: "a", State: state}}}
		if err := s.add(q, 2); err != nil {
			t.Fatal(err)
		}
		if err := s.write(s.textFile(q.ID, 0), []byte("x")); err != nil {
			t.Fatal(err)
		}
		return q.ID
	}
	open := add(stateQueued)
	second := add(stateDone)
	add(stateDone)
	last := add(stateDone)
	ids, _ := s.ids()
	if raw, _ := json.Marshal(ids); string(raw) != "[4,3,1]" {
		t.Errorf("kept %s", raw)
	}
	if _, err := os.Stat(s.textFile(second, 0)); err == nil {
		t.Error("the text of a forgotten question stayed")
	}
	if _, err := s.load(second); codeOf(err) != "not_found" {
		t.Error(err)
	}
	if err := os.Remove(s.file(last)); err != nil {
		t.Fatal(err)
	}
	if id := add(stateDone); id != 5 {
		t.Errorf("number %d was used before", id)
	}
	if _, err := s.load(open); err != nil {
		t.Error(err)
	}
}

// A run that was stopped while sending leaves an answer that fails by itself.
func TestStoppedSending(t *testing.T) {
	d := &desk{}
	a := &Answer{State: stateSending}
	if n, err := d.inquire(&Question{Created: now()}, a, nil); n != nil || err != nil {
		t.Errorf("%v %v", n, err)
	}
	n, err := d.inquire(&Question{Created: time.Now().Add(-2 * sendGrace).UTC().Format(time.RFC3339)}, a, nil)
	if err != nil || n == nil || n.State != stateFailed {
		t.Errorf("%v %v", n, err)
	}
}
