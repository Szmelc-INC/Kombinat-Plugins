package po

import (
	"fmt"
	"strings"
)

// Question is one "may ACTOR do ACTION".
type Question struct {
	Action  string
	Actor   string // who will act
	AskedBy string // who asks, as the core says
	Risk    *int   // the risk the caller declares, if any
	Vouched bool   // the asker's word on Actor is believed
}

// Answer says what the action needs and which rule decided.
type Answer struct {
	Need    string   `json:"need"`
	Action  string   `json:"action"`
	Actor   string   `json:"actor"`
	AskedBy string   `json:"asked_by"`
	Risk    *int     `json:"risk"` // null: nobody said
	Known   bool     `json:"known"`
	Rule    string   `json:"rule"`
	Why     string   `json:"why"`
	Notes   []string `json:"notes,omitempty"`
}

// matches reports whether pattern p names action, and how specific it is.
func matches(p, action string) (int, bool) {
	if p == action {
		return 1 << 20, true
	}
	prefix, wild := strings.CutSuffix(p, "*")
	return len(prefix), wild && strings.HasPrefix(action, prefix)
}

// listed finds the risk the human gave an action: the most specific pattern
// wins, and of the same pattern at two risks the higher one.
func (c Config) listed(action string) (risk int, pattern string, ok bool) {
	best := -1
	for r, list := range c.lists() {
		for _, p := range list {
			if n, hit := matches(p, action); hit && n >= best {
				best, risk, pattern, ok = n, r, p, true
			}
		}
	}
	return risk, pattern, ok
}

// Decide answers q. A declared risk only raises what the human wrote, an
// action nobody listed never needs nothing, and of several exceptions the
// strictest counts.
func (c Config) Decide(q Question) Answer {
	a := Answer{Action: q.Action, Actor: q.Actor, AskedBy: q.AskedBy, Risk: q.Risk}
	risk, pattern, known := c.listed(q.Action)
	a.Known = known
	if known {
		a.Rule = fmt.Sprintf("actions.risk_%d", risk)
		a.Why = fmt.Sprintf("%q in %s", pattern, a.Rule)
		if q.Risk != nil && *q.Risk > risk {
			risk = *q.Risk
			a.Rule = "risk.needs"
			a.Why += fmt.Sprintf(", but the caller declares risk %d", risk)
		}
		a.Risk = &risk
		a.Need = c.Risk.Needs[risk]
		a.Why += fmt.Sprintf("; risk %d needs: %s", risk, a.Need)
	} else {
		a.Need, a.Rule = c.Risk.Unknown, "risk.unknown"
		a.Why = "no list in actions names it; unknown actions need: " + a.Need
		if q.Risk != nil && strictness[c.Risk.Needs[*q.Risk]] > strictness[a.Need] {
			a.Need, a.Rule = c.Risk.Needs[*q.Risk], "risk.needs"
			a.Why = fmt.Sprintf("no list in actions names it; the caller declares risk %d, which needs: %s", *q.Risk, a.Need)
		}
	}

	base, found := strictness[a.Need], -1
	for i, e := range c.Exceptions {
		if e.empty() {
			continue
		}
		own := e.Actor == q.Actor
		// Whoever asks for another actor without being believed stays under its own stricter rules too.
		if !own && (q.Vouched || e.Actor != q.AskedBy) {
			continue
		}
		if _, hit := matches(e.Action, q.Action); !hit {
			continue
		}
		s := strictness[e.Need]
		if s < base {
			why := ""
			switch {
			case !own:
				continue
			case !known:
				why = "the action is in no list of actions"
			case *a.Risk > *e.UpToRisk:
				why = fmt.Sprintf("it reaches up to risk %d and this is risk %d", *e.UpToRisk, *a.Risk)
			case q.Actor != q.AskedBy && !q.Vouched:
				why = fmt.Sprintf("%s asks for %s and is not in gates.vouch_actors", q.AskedBy, q.Actor)
			}
			if why != "" {
				a.Notes = append(a.Notes, fmt.Sprintf("exceptions[%d] does not count: %s", i, why))
				continue
			}
		}
		if s > found {
			found = s
			a.Need, a.Rule = e.Need, fmt.Sprintf("exceptions[%d]", i)
			a.Why = fmt.Sprintf("the exception for %s on %q needs: %s", e.Actor, e.Action, e.Need)
			if e.Why != "" {
				a.Why += " (" + e.Why + ")"
			}
		}
	}
	return a
}
