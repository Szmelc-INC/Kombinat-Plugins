// Package po answers one question: may an actor do an action, and what does it
// need first: nothing, a stamp of the human, or never. The human's rules are
// the config; the module stores nothing.
package po

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"regexp"
	"slices"
	"strings"
	"unicode"
)

// What an action needs, from the loosest to the strictest.
const (
	Nothing = "nothing"
	Stamp   = "stamp"
	Never   = "never"
)

var strictness = map[string]int{Nothing: 0, Stamp: 1, Never: 2}

// maxRisk is the highest risk; read, write and exec are 0, 1 and 2.
const maxRisk = 3

// Exception is one rule of the human for one actor.
type Exception struct {
	Actor    string `json:"actor"`
	Action   string `json:"action"`
	Need     string `json:"need"`
	UpToRisk *int   `json:"up_to_risk"`
	Why      string `json:"why"`
}

func (e Exception) empty() bool { return e.Actor == "" && e.Action == "" && e.Need == "" }

// Config mirrors config.default.toml; tests/policies.sh checks that both agree.
type Config struct {
	Enabled bool `json:"enabled"`
	Risk    struct {
		Needs   []string `json:"needs"`
		Unknown string   `json:"unknown"`
	} `json:"risk"`
	Actions struct {
		Risk0 []string `json:"risk_0"`
		Risk1 []string `json:"risk_1"`
		Risk2 []string `json:"risk_2"`
		Risk3 []string `json:"risk_3"`
	} `json:"actions"`
	Exceptions []Exception `json:"exceptions"`
	Gates      struct {
		HumanActors []string `json:"human_actors"`
		VouchActors []string `json:"vouch_actors"`
	} `json:"gates"`
	Modules struct {
		Approvals string `json:"approvals"`
	} `json:"modules"`
	Preview struct {
		Events int `json:"events"`
	} `json:"preview"`
}

// lists are the action patterns by risk.
func (c Config) lists() [maxRisk + 1][]string {
	return [maxRisk + 1][]string{c.Actions.Risk0, c.Actions.Risk1, c.Actions.Risk2, c.Actions.Risk3}
}

// failure is an error with a code from the closed list in MODULE.md.
type failure struct{ code, msg string }

func (f failure) Error() string { return f.msg }

func fail(code, format string, a ...any) error { return failure{code, fmt.Sprintf(format, a...)} }

// Exit 0 of check, request and claim means "start"; every other code means "do not".
const (
	exitStamp = 8
	exitNever = 9
)

var exitCodes = map[string]int{"internal": 1, "invalid": 2, "not_found": 3, "conflict": 4, "config": 5, "forbidden": 7, Never: exitNever}

func codeOf(err error) string {
	var f failure
	if errors.As(err, &f) {
		return f.code
	}
	return "internal"
}

var (
	// actionRe is the form of the core's event actions; one word alone is an action too.
	actionRe  = regexp.MustCompile(`^[a-z][a-z0-9-]*(\.[a-z0-9_-]+)*$`)
	actorRe   = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:@-]{0,63}$`)
	moduleRe  = regexp.MustCompile(`^[a-z][a-z0-9]*(-[a-z0-9]+)*$`)
	maxAction = 100
)

func isAction(s string) bool { return len(s) <= maxAction && actionRe.MatchString(s) }

// isPattern accepts an action name or NAME.*; a bare * would make every unknown action known.
func isPattern(s string) bool { return isAction(strings.TrimSuffix(s, ".*")) }

func loadConfig() (Config, error) {
	var c Config
	c.Risk.Needs = []string{Nothing, Stamp, Stamp, Stamp}
	c.Risk.Unknown = Stamp
	c.Actions.Risk0 = []string{"read"}
	c.Actions.Risk1 = []string{"write"}
	c.Actions.Risk2 = []string{"exec"}
	c.Actions.Risk3 = []string{}
	c.Gates.HumanActors = []string{"cli", "web", "tui"}
	c.Gates.VouchActors = []string{}
	c.Modules.Approvals = "approvals"
	c.Preview.Events = 1000
	if raw := os.Getenv("KOMBINAT_CONFIG"); raw != "" {
		if err := json.Unmarshal([]byte(raw), &c); err != nil {
			return c, fail("config", "KOMBINAT_CONFIG: %v", err)
		}
	}
	if c.Exceptions == nil {
		c.Exceptions = []Exception{{UpToRisk: new(int)}}
	}
	return c, c.validate()
}

func (c Config) validate() error {
	if len(c.Risk.Needs) != maxRisk+1 {
		return fail("config", "risk.needs must hold %d entries, for risk 0 to %d", maxRisk+1, maxRisk)
	}
	for i, n := range c.Risk.Needs {
		s, ok := strictness[n]
		if !ok {
			return fail("config", "risk.needs[%d]: %q must be nothing, stamp or never", i, n)
		}
		if i > 0 && s < strictness[c.Risk.Needs[i-1]] {
			return fail("config", "risk.needs: risk %d must not need less than risk %d", i, i-1)
		}
	}
	if c.Risk.Unknown != Stamp && c.Risk.Unknown != Never {
		return fail("config", "risk.unknown must be stamp or never")
	}
	for risk, list := range c.lists() {
		for _, p := range list {
			if !isPattern(p) {
				return fail("config", "actions.risk_%d: %q is not an action such as mail.send or mail.*", risk, p)
			}
		}
	}
	for i, e := range c.Exceptions {
		if e.empty() {
			continue
		}
		key := fmt.Sprintf("exceptions[%d]", i)
		if !actorRe.MatchString(e.Actor) {
			return fail("config", "%s.actor: %q is not the name of one actor", key, e.Actor)
		}
		if !isPattern(e.Action) {
			return fail("config", "%s.action: %q is not an action such as mail.send or mail.*", key, e.Action)
		}
		if _, ok := strictness[e.Need]; !ok {
			return fail("config", "%s.need: %q must be nothing, stamp or never", key, e.Need)
		}
		if e.UpToRisk == nil && e.Need != Never {
			return fail("config", "%s.up_to_risk is missing: say up to which risk the exception may ask for less", key)
		}
		if e.UpToRisk != nil && (*e.UpToRisk < 0 || *e.UpToRisk > maxRisk) {
			return fail("config", "%s.up_to_risk must be 0 to %d", key, maxRisk)
		}
		if len(e.Why) > 300 || strings.ContainsFunc(e.Why, func(r rune) bool { return !unicode.IsPrint(r) }) {
			return fail("config", "%s.why must be one line of at most 300 bytes", key)
		}
	}
	for key, list := range map[string][]string{"gates.human_actors": c.Gates.HumanActors, "gates.vouch_actors": c.Gates.VouchActors} {
		for _, a := range list {
			if !actorRe.MatchString(a) {
				return fail("config", "%s: %q is not an actor name", key, a)
			}
		}
	}
	if !moduleRe.MatchString(c.Modules.Approvals) {
		return fail("config", "modules.approvals must be a module name")
	}
	if c.Preview.Events < 1 || c.Preview.Events > 5000 {
		return fail("config", "preview.events must be 1 to 5000")
	}
	return nil
}

// caller is who the core says asks; a run by hand without the core is "local".
func caller() string {
	if a := os.Getenv("KOMBINAT_ACTOR"); a != "" {
		return a
	}
	return "local"
}

func (c Config) human(actor string) bool {
	return actor == "local" && os.Getenv("KOMBINAT_ACTOR") == "" || slices.Contains(c.Gates.HumanActors, actor)
}

// vouches reports whether the caller's word on who acts is believed.
func (c Config) vouches(actor string) bool {
	return c.human(actor) || slices.Contains(c.Gates.VouchActors, actor)
}
