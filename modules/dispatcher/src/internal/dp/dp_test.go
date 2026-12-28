package dp

import (
	"errors"
	"strings"
	"testing"
)

func harness(name, access string) FleetAgent {
	return FleetAgent{Name: name, Kind: "harness", Access: access, Pool: name, Found: true}
}

func snap(agents ...FleetAgent) Snapshot {
	s := Snapshot{Agents: agents}
	for _, a := range agents {
		s.Pools = append(s.Pools, FleetPool{Pool: a.Pool, Agents: []string{a.Name}, State: "ok"})
	}
	return s
}

func why(p Pick, entry string) string {
	for _, c := range p.Candidates {
		if c.Entry == entry {
			if c.OK {
				return "ok"
			}
			return c.Why
		}
	}
	return "absent"
}

func TestNeedFor(t *testing.T) {
	c := Defaults()
	for _, tc := range []struct {
		in   NeedIn
		want string
	}{
		{NeedIn{}, "write/3/none/"},
		{NeedIn{Category: "research", Size: "XL"}, "research/5/read/"},
		{NeedIn{Hint: "code"}, "code/3/full/hold"},
		{NeedIn{Hint: "human"}, "/0//hold"},
		{NeedIn{Role: "chat", Complexity: 1}, "chat/1/none/"},
	} {
		n, err := c.NeedFor(tc.in)
		if err != nil {
			t.Fatal(err)
		}
		got := n.Role + "/" + string(rune('0'+n.Complexity)) + "/" + n.Needs + "/"
		if n.Hold != "" {
			got += "hold"
		}
		if got != tc.want {
			t.Errorf("%+v: got %s, want %s", tc.in, got, tc.want)
		}
	}
	c.Need.NoWorkdir = "plan"
	n, _ := c.NeedFor(NeedIn{Hint: "code"})
	if n.Role != "plan" || n.Needs != "read" || !n.Downgraded || n.Hold != "" {
		t.Errorf("no_workdir plan: %+v", n)
	}
	if _, err := c.NeedFor(NeedIn{Size: "XXL"}); err == nil {
		t.Error("a bad size passed")
	}
	// A working directory lets work that changes files through, and goes with nothing else.
	c.Need.NoWorkdir = "hold"
	if n, err := c.NeedFor(NeedIn{Hint: "code", Dir: true}); err != nil || n.Hold != "" || n.Needs != "full" || n.Downgraded {
		t.Errorf("code with a dir: %+v %v", n, err)
	}
	if _, err := c.NeedFor(NeedIn{Hint: "write", Dir: true}); err == nil || !strings.Contains(err.Error(), "needs full") {
		t.Errorf("a dir with work that needs no full tools: %v", err)
	}
}

func TestDirRefusal(t *testing.T) {
	d := &Dispatch{Dir: "/home/me/app"}
	for _, tc := range []struct {
		code int
		msg  string
		want bool
	}{
		{exitConfig, "worker: --dir: actor module:dispatcher may not choose a directory (workdir.actors)", true},
		{exitConfig, "worker: workdir.roots is empty, so no job runs in a directory of its own", true},
		{exitUsage, "worker: --dir /x is not a directory", true},
		{exitConfig, "worker: agent coder cannot run here: claude not on PATH", false},
		{exitInternal, "worker: --dir oddly", false},
	} {
		if got := dirRefusal(d, &RunError{Module: "worker", Code: tc.code, Msg: tc.msg}); got != tc.want {
			t.Errorf("%d %q: got %v", tc.code, tc.msg, got)
		}
	}
	if dirRefusal(&Dispatch{}, &RunError{Code: exitConfig, Msg: "worker: --dir: x"}) {
		t.Error("a dispatch without a dir never has a dir refusal")
	}
	for _, p := range []string{"", "app", "/a/../b", "/a/", "/a\nb"} {
		if checkDir(p) == nil {
			t.Errorf("checkDir(%q) passed", p)
		}
	}
	if err := checkDir("/home/me/app"); err != nil {
		t.Error(err)
	}
}

func TestChooseRefusesAndScores(t *testing.T) {
	c := Defaults()
	full := harness("coder-full", "full")
	out := harness("tired", "read")
	s := snap(harness("alpha", "read"), full, out, FleetAgent{Name: "tiny-0.6b", Kind: "local", Model: "tiny-0.6b", Pool: "gpu", Found: true})
	s.Pools[2].State, s.Pools[2].Why = "out", "8 of 8 jobs in the last 24 h"
	p, err := c.Choose(s, Need{Role: "review", Complexity: 3, Needs: "none"}, PickOpts{})
	if err != nil {
		t.Fatal(err)
	}
	if p.Agent != "alpha" || p.Required != 4 {
		t.Fatalf("pick %s at tier %d", p.Agent, p.Required)
	}
	if w := why(p, "auto-coder-full"); w != "full access, the work does not need it" {
		t.Errorf("full: %s", w)
	}
	if w := why(p, "auto-tired"); !strings.HasPrefix(w, "pool tired: 8 of 8") {
		t.Errorf("out pool: %s", w)
	}
	if w := why(p, "auto-tiny-0.6b"); w != "untrusted for review (give it a tier in config tiers)" {
		t.Errorf("untrusted: %s", w)
	}
	if p.Parts["fit"] != -4 || p.Parts["good_at"] != 1.5 {
		t.Errorf("parts: %v", p.Parts)
	}
	// Just enough: once someone reaches the tier, weaker agents drop out.
	c.Tiers = map[string]int{"tiny-0.6b": 4}
	p, _ = c.Choose(s, Need{Role: "review", Complexity: 3, Needs: "none"}, PickOpts{})
	if p.Agent != "tiny-0.6b" || why(p, "auto-alpha") != "tier 3 is below the required 4" {
		t.Errorf("just enough: %s, alpha %s", p.Agent, why(p, "auto-alpha"))
	}
}

func TestChooseCatalogRulesAndRetry(t *testing.T) {
	c := Defaults()
	cl := harness("claude", "read")
	cl.Models, cl.Efforts = []string{"sonnet", "opus", "haiku"}, []string{"low", "medium", "high", "xhigh"}
	clf := harness("claude-full", "full")
	clf.Pool = "claude"
	s := snap(cl, clf)
	p, err := c.Choose(s, Need{Role: "plan", Complexity: 5, Needs: "none"}, PickOpts{})
	if err != nil {
		t.Fatal(err)
	}
	if p.Entry != "claude-opus-xhigh" || p.Parts["prefer"] != 2 || p.Params["model"] != "opus" {
		t.Errorf("hardest plan: %s %v %v", p.Entry, p.Parts, p.Params)
	}
	if w := why(p, "claude-fable"); w != "turned off in the catalog (enabled = false)" {
		t.Errorf("fable: %s", w)
	}
	if why(p, "auto-claude") != "absent" {
		t.Error("a covered agent got an automatic entry")
	}
	// The caller's params replace the entry's and are checked the same way.
	_, err = c.Choose(s, Need{Role: "write", Complexity: 3, Needs: "none"}, PickOpts{Params: map[string]string{"model": "gpt"}})
	var nb *NobodyError
	if !errors.As(err, &nb) || !strings.Contains(err.Error(), "params: model gpt") {
		t.Errorf("caller params: %v", err)
	}
	// A retry excludes the agents that tried and asks one tier more.
	p, err = c.Choose(s, Need{Role: "write", Complexity: 3, Needs: "none"}, PickOpts{Exclude: []string{"claude"}, Attempt: 1})
	if err == nil || p.Agent != "" {
		t.Errorf("retry with nobody left picked %s", p.Agent)
	}
	if !strings.Contains(err.Error(), "attempt 2 → tier 4") || !strings.Contains(err.Error(), "already failed this work") {
		t.Errorf("retry message: %v", err)
	}
	// Forced: only that agent, the rules' tier bounds relax.
	c.Rules = append(c.Rules, Rule{ID: "cap", When: When{Role: []string{"write"}}, MaxTier: 2})
	p, err = c.Choose(s, Need{Role: "write", Complexity: 3, Needs: "none"}, PickOpts{Forced: "claude"})
	if err != nil || p.Agent != "claude" {
		t.Errorf("forced: %v %s", err, p.Agent)
	}
}

func TestConfigChecks(t *testing.T) {
	for _, raw := range []string{
		`{"auto": "Auto"}`, `{"need": {"no_workdir": "skip"}}`, `{"complexity": [0, 0]}`,
		`{"hints": {"x": {"role": "dance", "needs": "none"}}}`, `{"exclude": ["["]}`,
		`{"rules": [{"id": "r", "when": {"role": ["nope"]}}]}`, `{"modules": {"worker": "dispatcher"}}`,
	} {
		if _, err := LoadConfig(raw); err == nil {
			t.Errorf("%s passed", raw)
		}
	}
	if _, err := LoadConfig(`{"tiers": {"qwen": 3}, "weights": {"cost": 0}}`); err != nil {
		t.Error(err)
	}
}
