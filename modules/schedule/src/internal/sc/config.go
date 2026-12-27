// Package sc is the schedule module. It gives every approved proposal a time
// slot (apart from its neighbours, within the configured hours, below a daily
// cap, or where the human pinned it) and, in mode auto, hands due slots to the
// worker one at a time under the pace (DECISIONS.md 45). It answers "when";
// "who" belongs to the dispatcher (R16), and until that exists the config
// names the agent.
package sc

import (
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"
)

var (
	nameRe  = regexp.MustCompile(`^[a-z][a-z0-9]*(-[a-z0-9]+)*$`)
	valueRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:/@+-]{0,127}$`)
	actorRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:@-]{0,63}$`)
	clockRe = regexp.MustCompile(`^([01][0-9]|2[0-3]):[0-5][0-9]$`)
	hints   = []string{"code", "research", "write", "ops", "art", "human"}
)

// Modes: off plans and sends nothing, plan lays slots out but sends only what
// the human sends by hand, auto sends what is due under the pace.
const (
	ModeOff  = "off"
	ModePlan = "plan"
	ModeAuto = "auto"
)

var Modes = []string{ModeOff, ModePlan, ModeAuto}

// Pace is how fast slots are laid out and sends go out.
type Pace struct {
	PerHour         int `json:"per_hour"`
	MinGapMinutes   int `json:"min_gap_minutes"`
	PerDay          int `json:"per_day"`
	MaxInFlight     int `json:"max_in_flight"`
	MaxWaitingStamp int `json:"max_waiting_stamp"`
}

// Hours is the local-time window slots and automatic sends stay in; From
// equal to To means always open, From after To wraps over midnight.
type Hours struct {
	From string `json:"from"`
	To   string `json:"to"`
}

// Config mirrors config.default.toml.
type Config struct {
	Mode  string `json:"mode"`
	Pace  Pace   `json:"pace"`
	Hours Hours  `json:"hours"`
	Send  struct {
		Agent  string `json:"agent"`
		Model  string `json:"model"`
		Effort string `json:"effort"`
		Need   bool   `json:"need"`
		Dir    bool   `json:"dir"`
	} `json:"send"`
	Plan struct {
		SkipHints    []string `json:"skip_hints"`
		HoldHints    []string `json:"hold_hints"`
		MaxProposals int      `json:"max_proposals"`
	} `json:"plan"`
	Modules struct {
		Proposals string `json:"proposals"`
		Worker    string `json:"worker"`
	} `json:"modules"`
	Gates struct {
		HumanActors []string `json:"human_actors"`
		TickActors  []string `json:"tick_actors"`
	} `json:"gates"`
	Keep struct {
		Slots int `json:"slots"`
	} `json:"keep"`
}

// Defaults returns the values of config.default.toml.
func Defaults() Config {
	var c Config
	c.Mode = ModePlan
	c.Pace = Pace{PerHour: 2, MinGapMinutes: 20, PerDay: 16, MaxInFlight: 3, MaxWaitingStamp: 3}
	c.Hours = Hours{From: "09:00", To: "23:30"}
	c.Send.Agent, c.Send.Model, c.Send.Effort, c.Send.Need, c.Send.Dir = "claude", "", "", false, false
	c.Plan.SkipHints, c.Plan.HoldHints, c.Plan.MaxProposals = []string{"human"}, []string{"code", "ops"}, 500
	c.Modules.Proposals, c.Modules.Worker = "proposals", "worker"
	c.Gates.HumanActors = []string{"cli", "web", "tui"}
	c.Gates.TickActors = []string{"core:schedule"}
	c.Keep.Slots = 1000
	return c
}

// LoadConfig merges KOMBINAT_CONFIG (the core's merged JSON) over the
// defaults and checks every value.
func LoadConfig(raw string) (Config, error) {
	c := Defaults()
	if strings.TrimSpace(raw) != "" {
		if err := json.Unmarshal([]byte(raw), &c); err != nil {
			return c, fail(exitConfig, "KOMBINAT_CONFIG: %v", err)
		}
	}
	return c, c.check()
}

func (c *Config) check() error {
	bad := func(key, format string, a ...any) error {
		return fail(exitConfig, "config %s: %s", key, fmt.Sprintf(format, a...))
	}
	if !slices.Contains(Modes, c.Mode) {
		return bad("mode", "%q is not one of %s", c.Mode, strings.Join(Modes, ", "))
	}
	for _, r := range []struct {
		k         string
		v, lo, hi int
	}{
		{"pace.per_hour", c.Pace.PerHour, 1, 12}, {"pace.min_gap_minutes", c.Pace.MinGapMinutes, 0, 1440},
		{"pace.per_day", c.Pace.PerDay, 1, 1000}, {"pace.max_in_flight", c.Pace.MaxInFlight, 1, 100},
		{"pace.max_waiting_stamp", c.Pace.MaxWaitingStamp, 1, 100},
		{"plan.max_proposals", c.Plan.MaxProposals, 1, 10000}, {"keep.slots", c.Keep.Slots, 10, 100000},
	} {
		if r.v < r.lo || r.v > r.hi {
			return bad(r.k, "%d is outside %d–%d", r.v, r.lo, r.hi)
		}
	}
	for k, v := range map[string]string{"hours.from": c.Hours.From, "hours.to": c.Hours.To} {
		if !clockRe.MatchString(v) {
			return bad(k, "%q is not a 24-hour HH:MM time", v)
		}
	}
	if !nameRe.MatchString(c.Send.Agent) {
		return bad("send.agent", "%q is not a kebab-case agent name", c.Send.Agent)
	}
	for k, v := range map[string]string{"send.model": c.Send.Model, "send.effort": c.Send.Effort} {
		if v != "" && !valueRe.MatchString(v) {
			return bad(k, "%q is not a plain value", v)
		}
	}
	if c.Send.Dir && !c.Send.Need {
		return bad("send.dir", "true needs send.need = true: a directory goes only to a target that takes the need (modules.worker = \"dispatcher\")")
	}
	for k, list := range map[string][]string{"plan.skip_hints": c.Plan.SkipHints, "plan.hold_hints": c.Plan.HoldHints} {
		for _, h := range list {
			if !slices.Contains(hints, h) {
				return bad(k, "%q is not one of %s", h, strings.Join(hints, ", "))
			}
		}
	}
	for k, v := range map[string]string{"modules.proposals": c.Modules.Proposals, "modules.worker": c.Modules.Worker} {
		if !nameRe.MatchString(v) || v == "schedule" {
			return bad(k, "%q is not another module's name", v)
		}
	}
	for k, list := range map[string][]string{"gates.human_actors": c.Gates.HumanActors, "gates.tick_actors": c.Gates.TickActors} {
		for _, a := range list {
			if !actorRe.MatchString(a) {
				return bad(k, "%q is not an actor name", a)
			}
		}
	}
	return nil
}
