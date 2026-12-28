package po

import (
	"encoding/json"
	"strings"
	"testing"
)

const rules = `{
 "risk": {"needs": ["nothing", "stamp", "stamp", "never"], "unknown": "stamp"},
 "actions": {
  "risk_0": ["read", "wiki.list", "twice"],
  "risk_1": ["wiki.*", "twice"],
  "risk_2": ["wiki.import.*"],
  "risk_3": ["wiki.delete", "bank.*"]
 },
 "exceptions": [
  {"actor": "", "action": "", "need": "", "up_to_risk": 0, "why": ""},
  {"actor": "module:wiki", "action": "wiki.*", "need": "nothing", "up_to_risk": 1, "why": "its pages"},
  {"actor": "module:wiki", "action": "ghost.*", "need": "nothing", "up_to_risk": 3},
  {"actor": "module:mail", "action": "wiki.*", "need": "nothing", "up_to_risk": 3},
  {"actor": "module:mail", "action": "wiki.edit", "need": "stamp", "up_to_risk": 3},
  {"actor": "module:bad", "action": "wiki.*", "need": "never"},
  {"actor": "module:bank", "action": "bank.pay", "need": "stamp", "up_to_risk": 3}
 ],
 "gates": {"vouch_actors": ["module:desk"]}
}`

func TestDecide(t *testing.T) {
	t.Setenv("KOMBINAT_CONFIG", rules)
	c, err := loadConfig()
	if err != nil {
		t.Fatal(err)
	}
	for _, x := range []struct {
		action, actor, asker string
		risk                 int // -1: none declared
		need, rule           string
	}{
		{"read", "api", "api", -1, Nothing, "actions.risk_0"},
		{"wiki.list", "api", "api", -1, Nothing, "actions.risk_0"},
		{"wiki.edit", "api", "api", -1, Stamp, "actions.risk_1"},
		{"wiki.import.all", "api", "api", -1, Stamp, "actions.risk_2"},
		{"wiki.delete", "api", "api", -1, Never, "actions.risk_3"},
		{"twice", "api", "api", -1, Stamp, "actions.risk_1"},
		{"wiki", "api", "api", -1, Stamp, "risk.unknown"},
		{"wikipedia.read", "api", "api", -1, Stamp, "risk.unknown"},
		// a declared risk only raises
		{"read", "api", "api", 1, Stamp, "risk.needs"},
		{"read", "api", "api", 3, Never, "risk.needs"},
		{"wiki.delete", "api", "api", 0, Never, "actions.risk_3"},
		{"ghost.walk", "api", "api", 0, Stamp, "risk.unknown"},
		{"ghost.walk", "api", "api", 3, Never, "risk.needs"},
		// exceptions: reach, unknown actions, strictest of several
		{"wiki.edit", "module:wiki", "module:wiki", -1, Nothing, "exceptions[1]"},
		{"wiki.edit", "module:wiki", "module:wiki", 2, Stamp, "risk.needs"},
		{"wiki.import.all", "module:wiki", "module:wiki", -1, Stamp, "actions.risk_2"},
		{"wiki.delete", "module:wiki", "module:wiki", -1, Never, "actions.risk_3"},
		{"ghost.walk", "module:wiki", "module:wiki", -1, Stamp, "risk.unknown"},
		{"wiki.new", "module:mail", "module:mail", -1, Nothing, "exceptions[3]"},
		{"wiki.edit", "module:mail", "module:mail", -1, Stamp, "exceptions[4]"},
		{"wiki.list", "module:bad", "module:bad", -1, Never, "exceptions[5]"},
		{"bank.pay", "module:bank", "module:bank", -1, Stamp, "exceptions[6]"},
		// asking for somebody else
		{"wiki.edit", "module:wiki", "api", -1, Stamp, "actions.risk_1"},
		{"wiki.edit", "module:wiki", "module:desk", -1, Nothing, "exceptions[1]"},
		{"wiki.edit", "module:wiki", "cli", -1, Nothing, "exceptions[1]"},
		{"wiki.list", "api", "module:bad", -1, Never, "exceptions[5]"},
		{"wiki.list", "module:bad", "api", -1, Never, "exceptions[5]"},
		{"wiki.edit", "api", "module:wiki", -1, Stamp, "actions.risk_1"},
	} {
		q := Question{Action: x.action, Actor: x.actor, AskedBy: x.asker, Vouched: c.vouches(x.asker)}
		if x.risk >= 0 {
			q.Risk = &x.risk
		}
		a := c.Decide(q)
		if a.Need != x.need || a.Rule != x.rule || a.Why == "" {
			t.Errorf("%s by %s asked by %s, risk %d: %s (%s: %s), want %s (%s)", x.action, x.actor, x.asker, x.risk, a.Need, a.Rule, a.Why, x.need, x.rule)
		}
	}
	a := c.Decide(Question{Action: "wiki.delete", Actor: "module:wiki", AskedBy: "module:wiki"})
	if len(a.Notes) != 1 || !strings.Contains(a.Notes[0], "up to risk 1") {
		t.Errorf("notes: %q", a.Notes)
	}
}

func TestWhoStamped(t *testing.T) {
	for raw, want := range map[string][2]bool{
		`{"stamps":[{"verdict":"approve","by":"operator","actor":"cli"}]}`:                                {false, false},
		`{"stamps":[{"verdict":"approve","by":"policy","actor":"api"}]}`:                                  {true, false},
		`{"stamps":[{"verdict":"approve","by":"operator"}]}`:                                              {false, true},
		`{"stamps":[{"verdict":"approve","by":"operator","actor":""},{"verdict":"claim","actor":"cli"}]}`: {false, true},
		`{"stamps":[]}`: {false, false},
	} {
		var d approvalDoc
		if err := json.Unmarshal([]byte(raw), &d); err != nil {
			t.Fatal(err)
		}
		if got := [2]bool{d.byRule(), d.unchecked()}; got != want {
			t.Errorf("%s: %v, want %v", raw, got, want)
		}
	}
}

func TestBrokenConfig(t *testing.T) {
	for _, raw := range []string{
		`x`, `{"risk":{"needs":["nothing"]}}`, `{"risk":{"needs":["stamp","nothing","stamp","stamp"]}}`,
		`{"risk":{"needs":["nothing","stamp","stamp","maybe"]}}`, `{"risk":{"unknown":"nothing"}}`,
		`{"actions":{"risk_0":["*"]}}`, `{"actions":{"risk_0":[".*"]}}`, `{"actions":{"risk_0":["a*"]}}`, `{"actions":{"risk_3":[3]}}`,
		`{"exceptions":[{"actor":"*","action":"read","need":"nothing","up_to_risk":0}]}`,
		`{"exceptions":[{"actor":"api","action":"read","need":"nothing"}]}`,
		`{"exceptions":[{"actor":"api","action":"read","need":"nothing","up_to_risk":4}]}`,
		`{"exceptions":[{"actor":"api","action":"read","need":"yes","up_to_risk":0}]}`,
		`{"exceptions":[{"actor":"api","action":"","need":"never"}]}`,
		`{"exceptions":[{"actor":"api","action":"read","need":"never","why":"a\nb"}]}`,
	} {
		t.Setenv("KOMBINAT_CONFIG", raw)
		if _, err := loadConfig(); codeOf(err) != "config" {
			t.Errorf("%s: %v", raw, err)
		}
	}
}
