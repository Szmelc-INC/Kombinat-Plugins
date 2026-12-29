package main

import (
	"errors"
	"testing"
	"time"
)

func TestJudge(t *testing.T) {
	yes, no := true, false
	now := time.Now()
	reader := agent{Name: "reader", Driver: "claude", Access: "read", Tier: "read", Model: "small", Models: []string{"big"}, SharesPrompts: &no, Found: true}
	worker := agent{Name: "coder", Driver: "claude", Access: "full", Tier: "exec", SharesPrompts: &yes, Found: true}
	script := agent{Name: "script", Access: "read", Tier: "write", Found: true}
	looker := agent{Name: "looker", Driver: "claude", Access: "look", Tier: "read", Found: true}
	filer := agent{Name: "filer", Driver: "claude", Access: "look", Tier: "read", ReadDirs: []string{"/srv/notes"}, Found: true}
	both := agent{Name: "both", Driver: "claude", Access: "look", Tier: "read", ReadDirs: []string{"/srv/notes"}, Web: &yes, Found: true}
	silent := agent{Name: "silent", Found: true}
	gone := agent{Name: "gone", Driver: "codex", Access: "full", Tier: "exec", Missing: "codex is not on PATH"}
	probes := func(check, verdict string, days int, id int64) probe {
		return probe{ID: id, Agent: "coder", Check: check, Verdict: verdict, CheckedAt: now.Add(-time.Duration(days) * 24 * time.Hour)}
	}
	for _, c := range []struct {
		name        string
		a           agent
		capability  string
		allow, deny string
		verified    string
		probes      []probe
		probesErr   error
		setsErr     error
		may         bool
		state       string
	}{
		{name: "a runnable agent runs", a: reader, capability: "run", may: true, state: "declared"},
		{name: "read access writes nothing", a: reader, capability: "files.write", state: "declared"},
		{name: "read access says nothing of reading", a: reader, capability: "files.read", state: "unknown"},
		{name: "a web reader reads the web", a: looker, capability: "network", may: true, state: "declared"},
		{name: "a web reader reads no files", a: looker, capability: "files.read", state: "declared"},
		{name: "a file reader reads files", a: filer, capability: "files.read", may: true, state: "declared"},
		{name: "a file reader has no web", a: filer, capability: "network", state: "declared"},
		{name: "a reader of both", a: both, capability: "network", may: true, state: "declared"},
		{name: "a reader writes nothing", a: both, capability: "files.write", state: "declared"},
		{name: "a reader runs nothing", a: both, capability: "commands", state: "declared"},
		{name: "allow cannot let a reader write", a: both, capability: "files.write", allow: "*=files.write", state: "contradicted"},
		{name: "a reader takes no servers", a: looker, capability: "tools:cad", allow: "driver:claude=tools", state: "contradicted"},
		{name: "full access", a: worker, capability: "network", may: true, state: "declared"},
		{name: "own command at tier write", a: script, capability: "files.write", may: true, state: "declared"},
		{name: "own command, no word on commands", a: script, capability: "commands", state: "unknown"},
		{name: "an empty answer registers nothing", a: silent, capability: "files.write", state: "unknown"},
		{name: "private", a: reader, capability: "private", may: true, state: "declared"},
		{name: "sharing", a: worker, capability: "private", state: "declared"},
		{name: "sharing not stated", a: script, capability: "private", state: "unknown"},
		{name: "allow cannot lift sharing", a: worker, capability: "private", allow: "*=private", state: "contradicted"},
		{name: "own model", a: reader, capability: "model:small", may: true, state: "declared"},
		{name: "listed model", a: reader, capability: "model:big", may: true, state: "declared"},
		{name: "other model", a: reader, capability: "model:huge", state: "declared"},
		{name: "allow cannot add a model", a: reader, capability: "model:huge", allow: "reader=model", state: "contradicted"},
		{name: "family without a value", a: reader, capability: "model", allow: "*=model", state: "unknown"},
		{name: "a name nobody knows", a: worker, capability: "mail.send", state: "unknown"},
		{name: "a name the human registers", a: worker, capability: "mail.send", allow: "coder=mail.send", may: true, state: "declared"},
		{name: "for another agent", a: reader, capability: "mail.send", allow: "coder=mail.send", state: "unknown"},
		{name: "by driver", a: reader, capability: "conversation", allow: "driver:claude=conversation", may: true, state: "declared"},
		{name: "driver of a raw command", a: script, capability: "conversation", allow: "driver:claude=conversation", state: "unknown"},
		{name: "deny wins", a: worker, capability: "network", allow: "*=network", deny: "coder=network", state: "declared"},
		{name: "tools need a word", a: reader, capability: "tools:cad", state: "unknown"},
		{name: "tools allowed", a: reader, capability: "tools:cad", allow: "driver:claude=tools", may: true, state: "declared"},
		{name: "one set allowed", a: reader, capability: "tools:cad", allow: "reader=tools:web", state: "unknown"},
		{name: "no such set", a: reader, capability: "tools:nope", allow: "*=tools", state: "contradicted"},
		{name: "sets unreadable", a: reader, capability: "tools:cad", allow: "*=tools", setsErr: errors.New("x"), state: "unknown"},
		{name: "a probe agrees", a: worker, capability: "files.write", probes: []probe{probes("write", "yes", 1, 1)}, may: true, state: "verified"},
		{name: "a probe denies", a: worker, capability: "network", probes: []probe{probes("network", "no", 1, 1)}, state: "contradicted"},
		{name: "the newest probe counts", a: worker, capability: "run", probes: []probe{probes("", "ready", 1, 2), probes("", "failed", 2, 1)}, may: true, state: "verified"},
		{name: "pending says nothing", a: worker, capability: "run", probes: []probe{probes("", "pending", 0, 3), probes("", "failed", 2, 1)}, state: "contradicted"},
		{name: "unknown check and word", a: worker, capability: "run", probes: []probe{probes("smell", "failed", 1, 1), probes("", "odd", 1, 2), probes("answer", "no", 1, 3)}, may: true, state: "declared"},
		{name: "an old yes does not verify", a: worker, capability: "run", probes: []probe{probes("", "ready", 40, 1)}, may: true, state: "declared"},
		{name: "an old no stays", a: worker, capability: "run", probes: []probe{probes("", "failed", 40, 1)}, state: "contradicted"},
		{name: "unreadable probes", a: worker, capability: "network", probesErr: errors.New("x"), state: "declared"},
		{name: "an undecided probe", a: worker, capability: "network", probes: []probe{probes("network", "unknown", 0, 2), probes("network", "yes", 1, 1)}, may: true, state: "verified"},
		{name: "must be verified", a: worker, capability: "network", verified: "network", state: "declared"},
		{name: "is verified", a: worker, capability: "network", verified: "network", probes: []probe{probes("network", "yes", 1, 1)}, may: true, state: "verified"},
		{name: "not here: run", a: gone, capability: "run", state: "declared"},
		{name: "not here: anything", a: gone, capability: "files.write", state: "declared"},
	} {
		s := &sources{now: now, sets: []string{"cad"}, proofs: newest(c.probes), probesErr: c.probesErr, setsErr: c.setsErr}
		s.cfg.Probes.MaxAgeDays = 30
		s.cfg.allow, s.cfg.deny = rules(c.allow), rules(c.deny)
		if c.verified != "" {
			s.cfg.Require.Verified = []string{c.verified}
		}
		if e := s.judge(c.a, c.capability); e.May != c.may || e.State != c.state || e.Why == "" {
			t.Errorf("%s: may %v, %s (%s); want %v, %s", c.name, e.May, e.State, e.Why, c.may, c.state)
		}
	}
	// A probe that saw it registers nothing.
	s := &sources{now: now, proofs: map[string]proof{"script network": {1, "ready", true, now}}}
	if e := s.judge(script, "network"); e.May || e.State != "unknown" || e.Proof == nil {
		t.Errorf("a proof without a registration: %+v", e)
	}
}

func rules(s string) []rule {
	if s == "" {
		return nil
	}
	c := Config{}
	for i := range s {
		if s[i] == '=' {
			c.allow = append(c.allow, rule{s[:i], s[i+1:]})
			break
		}
	}
	return c.allow
}

func TestClean(t *testing.T) {
	if got := clean("a\x1b[31m\nb"); got != "a [31m b" {
		t.Errorf("clean: %q", got)
	}
}
