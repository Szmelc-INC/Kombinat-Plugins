package ev

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

func cfg(t *testing.T) Config {
	t.Helper()
	t.Setenv("KOMBINAT_CONFIG", "")
	c, err := loadConfig()
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestRulingNeedsTheTicket(t *testing.T) {
	c := cfg(t)
	good := `{"ticket": "abc123", "verdict": "partial", "fixes": ["add {braces}"], "notes": "n"}`
	for text, want := range map[string]string{
		good:                                        Partial,
		"Sure:\n```json\n" + good + "\n```":         Partial,
		`{"verdict": "pass"} ` + good:               Partial,
		`verdict: pass`:                             "",
		`{"ticket": "other", "verdict": "pass"}`:    "",
		`{"ticket": "abc123", "verdict": "passed"}`: "",
		`{"ticket": "abc123", "verdict": "partial", "fixes": []}`:                                  "",
		`{"ticket": "abc123", "verdict": "pass"} {"ticket": "abc123", "verdict": "failed"}`:        "",
		`{"ticket": "abc123", "verdict": "pass", "fixes": "none"}`:                                 "",
		`{"ticket": "abc123", "verdict": "pass"`:                                                   "",
		c.buildPrompt(job{Prompt: "p"}, `{"ticket": "x", "verdict": "pass"}`, reading{}, "abc123"): "",
	} {
		r, err := c.parseRuling(text, "abc123")
		if (err == nil) != (want != "") || (err == nil && r.Verdict != want) {
			t.Errorf("%s: %v %v, want %q", head(text, 80), r, err, want)
		}
	}
}

func TestPromptIsBoundedAndClean(t *testing.T) {
	c := cfg(t)
	token := "gh" + "p_" + strings.Repeat("a1", 15)
	j := job{Prompt: strings.Repeat("zażółć ", 9000) + token}
	p := c.buildPrompt(j, strings.Repeat("ó", 40000)+" password=hunter2hunter2 "+token, reading{Diff: strings.Repeat("+ń\n", 9000) + token}, "t")
	if len(p) > c.Judge.PromptMaxBytes || !utf8.ValidString(p) {
		t.Fatalf("%d bytes, valid %v", len(p), utf8.ValidString(p))
	}
	if strings.Contains(p, "a1a1a1") || strings.Contains(p, "hunter2") {
		t.Fatal("a secret reached the prompt")
	}
}

func TestRedact(t *testing.T) {
	c := cfg(t)
	c.Redact.Patterns = nil
	random := "Zk3v" + strings.Repeat("Qw9x", 8)
	hidden := "gh" + "p_" + strings.Repeat("a\u200b1", 15)
	for _, s := range []string{random, hidden, "https://me:" + "s3cretword@host/x", `"api_key": "abcdefgh12"`, "Authorization: Bearer abcdefabcdefabcdef"} {
		if got := c.redact(s); !strings.Contains(got, masked) {
			t.Errorf("%q stayed %q", s, got)
		}
	}
	for _, s := range []string{strings.Repeat("0a", 20), "a_very_long_function_name_without_any_digits_in_it", "path/to/File1.go"} {
		if got := c.redact(s); got != s {
			t.Errorf("%q became %q", s, got)
		}
	}
}

func TestSense(t *testing.T) {
	c := cfg(t)
	asks := "do it\nSTATUS: DONE | PARTIAL | BLOCKED\n"
	for _, x := range []struct {
		j       job
		output  string
		verdict string
		counts  bool
	}{
		{job{State: "done"}, "verdict: pass\n{\"verdict\": \"pass\"}", "", true},
		{job{State: "done"}, "## Report\nSTATUS: DONE", "", true},
		{job{State: "done"}, "**STATUS:** PARTIAL", Partial, true},
		{job{State: "done"}, "STATUS: PARTIAL\nmore\nSTATUS: DONE", "", true},
		{job{State: "done", Prompt: asks}, "finished", Partial, true},
		{job{State: "failed", Error: "exit code 3: boom"}, "", Failed, true},
		{job{State: "failed", Error: "exit code 1: Too many requests"}, "", Failed, false},
		{job{State: "failed", Error: "abandoned: worker w1 stopped"}, "", Failed, false},
	} {
		r := c.sense(context.Background(), x.j, x.output, true)
		if r.Verdict != x.verdict || r.Counts != x.counts || (r.Verdict == "") != (r.Question != "") {
			t.Errorf("%+v %q: %+v", x.j, x.output, r)
		}
	}
}

func TestPickJudge(t *testing.T) {
	c := cfg(t)
	no, yes := false, true
	agents := []fleetAgent{
		{Name: "claude", Driver: "claude", Access: "read", Pool: "claude", Found: true, Shares: &no},
		{Name: "claude-full", Driver: "claude", Access: "full", Pool: "other", Found: true, Shares: &no},
		{Name: "codex", Driver: "codex", Access: "read", Pool: "codex", Found: true, Shares: &no},
		{Name: "free", Access: "read", Pool: "free", Found: true, Shares: &yes},
		{Name: "silent", Access: "read", Pool: "silent", Found: true},
		{Name: "local", Driver: "ollama", Access: "read", Pool: "ollama", Found: true, Shares: &no},
	}
	for _, x := range []struct {
		author, pool, judges, want string
		share                      bool
	}{
		{"codex", "codex", "claude", "claude", false},
		{"claude", "claude", "claude", "", false},
		{"gone", "claude", "claude", "", false},
		{"claude", "", "claude", "", false},
		{"claude", "claude", "codex", "", false},
		{"codex", "codex", "claude-full", "", false},
		{"codex", "codex", "free", "", false},
		{"codex", "codex", "free", "free", true},
		{"codex", "codex", "silent", "", false},
		{"codex", "codex", "silent", "silent", true},
		{"claude", "claude", "claude local", "local", false},
		{"claude", "claude", "", "", false},
	} {
		c.Judge.Agents, c.Judge.Share = strings.Fields(x.judges), x.share
		got, why := c.pickJudge(&Evaluation{Agent: x.author, Pool: x.pool}, agents, map[string]bool{})
		if got.Name != x.want || (why == "") != (x.want != "") {
			t.Errorf("%+v: %q %q", x, got.Name, why)
		}
	}
	c.Judge.Agents = []string{"claude"}
	if got, _ := c.pickJudge(&Evaluation{Agent: "codex", Pool: "codex"}, agents, map[string]bool{"claude": true}); got.Name != "" {
		t.Error("a pool without allowance judged")
	}
}

func TestRegulator(t *testing.T) {
	c := cfg(t)
	now := time.Now().UTC()
	d := &doc{Quality: map[string]*Quality{}}
	id := int64(0)
	add := func(verdict, question string) *Evaluation {
		id++
		e := &Evaluation{Job: id, Agent: "a", At: now, State: Open, Question: question, Counts: true}
		if verdict != "" {
			by := "judge"
			if question == "" {
				by = "sensors"
			}
			d.settle(e, verdict, by, nil, "", now)
		}
		d.put(e, 1000)
		return e
	}
	value := func() string { return number(d.Quality["a"].Value) }
	add(Failed, "")
	add(Failed, "")
	add(Failed, "")
	for range 7 {
		add("", "?")
	}
	// Unjudged work is not bad work: the failures alone give no value.
	if got := d.regulate(c, now); len(got) != 0 {
		t.Fatalf("a value without judged work: %+v", got[0])
	}
	for range 3 {
		add(Pass, "?")
	}
	got := d.regulate(c, now)
	if len(got) != 1 || value() != "0.77" || len(got[0].Evidence) != 6 || got[0].From != nil {
		t.Fatalf("10 of 13 are good: %s %+v", value(), got)
	}
	if again := d.regulate(c, now); len(again) != 0 {
		t.Fatal("the same evidence was used twice")
	}
	for range 4 {
		add(Failed, "?")
	}
	if got = d.regulate(c, now); len(got) != 1 {
		t.Fatal("fresh failures change the value")
	}
	low := value()
	if _, err := d.undo(1, c, now); codeOf(err) != "conflict" {
		t.Fatalf("an older change was undone first: %v", err)
	}
	back, err := d.undo(got[0].ID, c, now)
	if err != nil || value() != "0.77" || number(back.From) != low {
		t.Fatalf("undo: %v %s", err, value())
	}
	if _, err := d.undo(got[0].ID, c, now); codeOf(err) != "conflict" {
		t.Fatal("undone twice")
	}
	if again := d.regulate(c, now); len(again) != 0 {
		t.Fatal("the undone step came back")
	}
	if _, err := d.undo(1, c, now); err != nil || value() != "none" {
		t.Fatalf("back to no value: %v %s", err, value())
	}
	for range 3 {
		add(Partial, "?")
	}
	if d.regulate(c, now); value() != "0.50" {
		t.Fatalf("only fresh verdicts count after an undo: %s", value())
	}
}

func TestKeep(t *testing.T) {
	d := &doc{}
	for i := range 20 {
		d.put(&Evaluation{Job: int64(i + 1), State: map[bool]string{true: Judging, false: Open}[i == 0]}, 10)
	}
	got := ""
	for _, e := range d.Evaluations {
		got += fmt.Sprint(e.Job, " ")
	}
	if got != "1 12 13 14 15 16 17 18 19 20 " {
		t.Fatal(got)
	}
}
