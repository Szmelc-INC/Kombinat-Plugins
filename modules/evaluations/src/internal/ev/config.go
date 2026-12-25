// Package ev judges finished worker jobs: sensors first, then a judge agent
// without tools when they leave a question, then a regulator that turns the
// verdicts into a quality per agent.
package ev

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"regexp"
	"slices"
)

// Config mirrors config.default.toml; tests/evaluations.sh checks that both agree.
type Config struct {
	Enabled bool `json:"enabled"`
	Scan    struct {
		Batch          int      `json:"batch"`
		SkipAgents     []string `json:"skip_agents"`
		SkipRequesters []string `json:"skip_requesters"`
	} `json:"scan"`
	Sensors struct {
		RequireReport bool   `json:"require_report"`
		RequireCommit bool   `json:"require_commit"`
		LimitPattern  string `json:"limit_pattern"`
	} `json:"sensors"`
	Judge struct {
		Enabled        bool     `json:"enabled"`
		Agents         []string `json:"agents"`
		Share          bool     `json:"share"`
		PerDay         int      `json:"per_day"`
		MaxAgeHours    int      `json:"max_age_hours"`
		MaxTries       int      `json:"max_tries"`
		GiveUpMinutes  int      `json:"give_up_minutes"`
		PromptMaxBytes int      `json:"prompt_max_bytes"`
		DiffMaxBytes   int      `json:"diff_max_bytes"`
	} `json:"judge"`
	Regulator struct {
		Enabled    bool    `json:"enabled"`
		MinSamples int     `json:"min_samples"`
		WindowDays int     `json:"window_days"`
		MinStep    float64 `json:"min_step"`
	} `json:"regulator"`
	Redact struct {
		Patterns []string `json:"patterns"`
	} `json:"redact"`
	Modules struct {
		Worker string `json:"worker"`
		Fleet  string `json:"fleet"`
	} `json:"modules"`
	Gates struct {
		HumanActors []string `json:"human_actors"`
		TickActors  []string `json:"tick_actors"`
	} `json:"gates"`
	Keep struct {
		Evaluations int `json:"evaluations"`
		Changes     int `json:"changes"`
	} `json:"keep"`

	limit *regexp.Regexp
	extra []*regexp.Regexp
}

// failure is an error with a code from the closed list in MODULE.md.
type failure struct{ code, msg string }

func (f failure) Error() string { return f.msg }

func fail(code, format string, a ...any) error { return failure{code, fmt.Sprintf(format, a...)} }

var exitCodes = map[string]int{"internal": 1, "invalid": 2, "not_found": 3, "conflict": 4, "config": 5, "forbidden": 7}

func codeOf(err error) string {
	var f failure
	if errors.As(err, &f) {
		return f.code
	}
	return "internal"
}

var moduleName = regexp.MustCompile(`^[a-z][a-z0-9]*(-[a-z0-9]+)*$`)

func loadConfig() (Config, error) {
	var c Config
	c.Scan.Batch = 20
	c.Scan.SkipAgents = []string{"echo"}
	c.Scan.SkipRequesters = []string{"module:fleet"}
	c.Sensors.LimitPattern = `(?i)(rate.?limit|quota|too many requests|usage limit|\b429\b)`
	c.Judge.Agents = []string{"claude"}
	c.Judge.PerDay = 5
	c.Judge.MaxAgeHours = 24
	c.Judge.MaxTries = 2
	c.Judge.GiveUpMinutes = 120
	c.Judge.PromptMaxBytes = 11000
	c.Judge.DiffMaxBytes = 4000
	c.Regulator.Enabled = true
	c.Regulator.MinSamples = 3
	c.Regulator.WindowDays = 30
	c.Regulator.MinStep = 0.05
	c.Redact.Patterns = []string{}
	c.Modules.Worker = "worker"
	c.Modules.Fleet = "fleet"
	c.Gates.HumanActors = []string{"cli", "web", "tui"}
	c.Gates.TickActors = []string{"core:schedule"}
	c.Keep.Evaluations = 1000
	c.Keep.Changes = 200
	if raw := os.Getenv("KOMBINAT_CONFIG"); raw != "" {
		if err := json.Unmarshal([]byte(raw), &c); err != nil {
			return c, fail("config", "KOMBINAT_CONFIG: %v", err)
		}
	}
	for _, r := range []struct {
		key         string
		v, min, max int
	}{
		{"scan.batch", c.Scan.Batch, 1, 50},
		{"judge.per_day", c.Judge.PerDay, 0, 200},
		{"judge.max_age_hours", c.Judge.MaxAgeHours, 1, 720},
		{"judge.max_tries", c.Judge.MaxTries, 1, 5},
		{"judge.give_up_minutes", c.Judge.GiveUpMinutes, 5, 1440},
		{"judge.prompt_max_bytes", c.Judge.PromptMaxBytes, 5000, 60000},
		{"judge.diff_max_bytes", c.Judge.DiffMaxBytes, 0, 40000},
		{"regulator.min_samples", c.Regulator.MinSamples, 1, 100},
		{"regulator.window_days", c.Regulator.WindowDays, 1, 365},
		{"keep.evaluations", c.Keep.Evaluations, 10, 10000},
		{"keep.changes", c.Keep.Changes, 10, 2000},
	} {
		if r.v < r.min || r.v > r.max {
			return c, fail("config", "%s must be %d to %d", r.key, r.min, r.max)
		}
	}
	if !(c.Regulator.MinStep >= 0.01 && c.Regulator.MinStep <= 1) {
		return c, fail("config", "regulator.min_step must be 0.01 to 1")
	}
	for key, name := range map[string]string{"modules.worker": c.Modules.Worker, "modules.fleet": c.Modules.Fleet} {
		if !moduleName.MatchString(name) {
			return c, fail("config", "%s must be a module name", key)
		}
	}
	for _, a := range c.Judge.Agents {
		if !moduleName.MatchString(a) {
			return c, fail("config", "judge.agents: %q is not an agent name", a)
		}
	}
	var err error
	if c.Sensors.LimitPattern != "" {
		if c.limit, err = regexp.Compile(c.Sensors.LimitPattern); err != nil {
			return c, fail("config", "sensors.limit_pattern: %v", err)
		}
	}
	for _, p := range c.Redact.Patterns {
		re, err := regexp.Compile(p)
		if err != nil {
			return c, fail("config", "redact.patterns: %v", err)
		}
		c.extra = append(c.extra, re)
	}
	return c, nil
}

// human reports whether a person asks. Only the core sets KOMBINAT_ACTOR, so a
// run by hand without the core counts as the human.
func (c Config) human() bool {
	actor := os.Getenv("KOMBINAT_ACTOR")
	return actor == "" || slices.Contains(c.Gates.HumanActors, actor)
}

func (c Config) mayTick() bool {
	return c.human() || slices.Contains(c.Gates.TickActors, os.Getenv("KOMBINAT_ACTOR"))
}
