// Package as turns a sentence of the human into an answer and, where something
// should change, into proposed actions that only a confirmation carries out.
// The model is a job of the worker, or with agent.live a program that stays.
package as

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"regexp"
	"slices"
)

// Config mirrors config.default.toml; tests/assistant.sh checks that both agree.
type Config struct {
	Enabled bool `json:"enabled"`
	Agent   struct {
		Via     string `json:"via"`
		Name    string `json:"name"`
		Model   string `json:"model"`
		Effort  string `json:"effort"`
		Share   bool   `json:"share"`
		Timeout int    `json:"timeout_seconds"`
		Live    bool   `json:"live"`
		Idle    int    `json:"live_idle_seconds"`
	} `json:"agent"`
	Talk struct {
		Turns int `json:"turns"`
	} `json:"talk"`
	Prompt struct {
		MaxBytes int    `json:"max_bytes"`
		About    string `json:"about"`
	} `json:"prompt"`
	Look struct {
		Allow []string `json:"allow"`
	} `json:"look"`
	Remote struct {
		Actors []string `json:"actors"`
		State  []string `json:"state"`
		Look   []string `json:"look"`
	} `json:"remote"`
	Actions struct {
		Allow        []string `json:"allow"`
		ValidMinutes int      `json:"valid_minutes"`
		Max          int      `json:"max"`
	} `json:"actions"`
	Keep struct {
		Conversations int `json:"conversations"`
		Turns         int `json:"turns"`
		Days          int `json:"days"`
	} `json:"keep"`
	Redact struct {
		Patterns []string `json:"patterns"`
	} `json:"redact"`
	Modules struct {
		Worker      string `json:"worker"`
		Fleet       string `json:"fleet"`
		Dispatcher  string `json:"dispatcher"`
		Tasks       string `json:"tasks"`
		Approvals   string `json:"approvals"`
		Proposals   string `json:"proposals"`
		Schedule    string `json:"schedule"`
		Workflows   string `json:"workflows"`
		Sessions    string `json:"sessions"`
		Memory      string `json:"memory"`
		Evaluations string `json:"evaluations"`
		Skills      string `json:"skills"`
		Coop        string `json:"coop"`
		Control     string `json:"control"`
	} `json:"modules"`
	Gates struct {
		Talk    []string `json:"talk_actors"`
		Confirm []string `json:"confirm_actors"`
		LowRisk []string `json:"low_risk_actors"`
	} `json:"gates"`

	masks []*regexp.Regexp
}

const (
	viaWorker     = "worker"
	viaDispatcher = "dispatcher"
	autoAgent     = "auto"
	self          = "module:assistant" // the actor other modules see
)

var (
	nameRe  = regexp.MustCompile(`^[a-z][a-z0-9]*(-[a-z0-9]+)*$`)
	actorRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:@-]{0,63}$`)
	valueRe = regexp.MustCompile(`^[A-Za-z0-9._:/@+][A-Za-z0-9._:/@+-]{0,127}$`)
)

// failure is an error with a code from the closed list in MODULE.md.
type failure struct{ code, msg string }

func (f failure) Error() string { return f.msg }

func fail(code, format string, a ...any) error { return failure{code, fmt.Sprintf(format, a...)} }

var exitCodes = map[string]int{"internal": 1, "invalid": 2, "not_found": 3, "conflict": 4, "busy": 4, "config": 5, "unavailable": 6, "forbidden": 7}

func codeOf(err error) string {
	var f failure
	if errors.As(err, &f) {
		return f.code
	}
	return "internal"
}

func loadConfig() (Config, error) {
	var c Config
	c.Agent.Via, c.Agent.Name, c.Agent.Timeout = viaWorker, "claude", 120
	c.Agent.Idle = 600
	c.Talk.Turns = 6
	c.Prompt.MaxBytes = 12000
	c.Actions.Allow, c.Actions.ValidMinutes, c.Actions.Max = kindNames(), 30, 3
	c.Keep.Conversations, c.Keep.Turns, c.Keep.Days = 50, 40, 30
	c.Redact.Patterns = []string{}
	m := &c.Modules
	m.Worker, m.Fleet, m.Dispatcher, m.Tasks = "worker", "fleet", "dispatcher", "tasks"
	m.Approvals, m.Proposals, m.Schedule, m.Workflows = "approvals", "proposals", "schedule", "workflows"
	c.Look.Allow = lookNames()
	c.Remote.Actors = []string{"module:discord"}
	c.Remote.State = []string{"agents", "jobs", "limits", "proposals", "requests", "schedule", "tasks", "workflows"}
	c.Remote.Look = []string{"health"}
	c.Modules.Sessions = "sessions"
	c.Modules.Memory = "memory5"
	c.Modules.Evaluations = "evaluations"
	c.Modules.Skills = "skills"
	c.Modules.Coop = "coop"
	c.Modules.Control = "control"
	c.Gates.Talk = []string{"cli", "web", "tui", "module:discord", "module:voice"}
	c.Gates.Confirm = []string{"cli", "web", "tui"}
	c.Gates.LowRisk = []string{}
	if raw := os.Getenv("KOMBINAT_CONFIG"); raw != "" {
		if err := json.Unmarshal([]byte(raw), &c); err != nil {
			return c, fail("config", "KOMBINAT_CONFIG: %v", err)
		}
	}
	return c, c.check()
}

func (c *Config) check() error {
	for _, r := range []struct {
		key         string
		v, min, max int
	}{
		{"agent.timeout_seconds", c.Agent.Timeout, 20, 900},
		{"agent.live_idle_seconds", c.Agent.Idle, 5, 86400},
		{"prompt.about (characters)", len([]rune(c.Prompt.About)), 0, 1500},
		{"talk.turns", c.Talk.Turns, 0, 20},
		{"prompt.max_bytes", c.Prompt.MaxBytes, minPrompt, 60000},
		{"actions.valid_minutes", c.Actions.ValidMinutes, 1, 1440},
		{"actions.max", c.Actions.Max, 1, 10},
		{"keep.conversations", c.Keep.Conversations, 1, 500},
		{"keep.turns", c.Keep.Turns, 1, 200},
		{"keep.days", c.Keep.Days, 1, 3650},
	} {
		if r.v < r.min || r.v > r.max {
			return fail("config", "%s must be %d to %d", r.key, r.min, r.max)
		}
	}
	if c.Agent.Via != viaWorker && c.Agent.Via != viaDispatcher {
		return fail("config", "agent.via must be worker or dispatcher")
	}
	if c.Agent.Live && c.Agent.Via != viaWorker {
		return fail("config", "agent.live needs agent.via = \"worker\"")
	}
	if !nameRe.MatchString(c.Agent.Name) || (c.Agent.Name == autoAgent && c.Agent.Via == viaWorker) {
		return fail("config", "agent.name: %q is not an agent's name (auto needs agent.via = \"dispatcher\")", c.Agent.Name)
	}
	for key, v := range map[string]string{"agent.model": c.Agent.Model, "agent.effort": c.Agent.Effort} {
		if v != "" && !valueRe.MatchString(v) {
			return fail("config", "%s: %q is not a plain value", key, v)
		}
	}
	for key, list := range map[string][]string{"look.allow": c.Look.Allow, "remote.look": c.Remote.Look} {
		for _, k := range list {
			if _, ok := looks[k]; !ok {
				return fail("config", "%s: nothing is called %q", key, k)
			}
		}
	}
	for _, k := range c.Remote.State {
		if !slices.Contains(stateNames, k) {
			return fail("config", "remote.state: nothing is called %q", k)
		}
	}
	for _, k := range c.Actions.Allow {
		if _, ok := kinds[k]; !ok {
			return fail("config", "actions.allow: there is no action %q", k)
		}
	}
	m := c.Modules
	needed := map[string]string{"modules.worker": m.Worker, "modules.fleet": m.Fleet}
	if c.Agent.Via == viaDispatcher {
		needed["modules.dispatcher"] = m.Dispatcher
	}
	for key, v := range needed {
		if v == "" {
			return fail("config", "%s must name a module", key)
		}
	}
	for key, v := range map[string]string{"modules.worker": m.Worker, "modules.fleet": m.Fleet, "modules.dispatcher": m.Dispatcher, "modules.tasks": m.Tasks,
		"modules.approvals": m.Approvals, "modules.proposals": m.Proposals, "modules.schedule": m.Schedule, "modules.workflows": m.Workflows,
		"modules.sessions": m.Sessions, "modules.memory": m.Memory, "modules.evaluations": m.Evaluations, "modules.skills": m.Skills, "modules.coop": m.Coop, "modules.control": m.Control} {
		if v != "" && (!nameRe.MatchString(v) || v == "assistant") {
			return fail("config", "%s: %q is not another module's name", key, v)
		}
	}
	for key, list := range map[string][]string{"remote.actors": c.Remote.Actors, "gates.talk_actors": c.Gates.Talk, "gates.confirm_actors": c.Gates.Confirm, "gates.low_risk_actors": c.Gates.LowRisk} {
		for _, a := range list {
			if !actorRe.MatchString(a) {
				return fail("config", "%s: %q is not an actor name", key, a)
			}
		}
	}
	if slices.Contains(c.Gates.Confirm, "module:voice") {
		return fail("config", "gates.confirm_actors: module:voice may never confirm everything; gates.low_risk_actors is for it")
	}
	c.masks = nil
	for _, p := range c.Redact.Patterns {
		re, err := regexp.Compile(p)
		if err != nil || p == "" || re.MatchString("") {
			return fail("config", "redact.patterns: %q is not a pattern, or it matches everything", p)
		}
		c.masks = append(c.masks, re)
	}
	return nil
}

// allowed checks the caller against a gate; a run by hand without the core is the human.
func allowed(list []string) bool {
	a := os.Getenv("KOMBINAT_ACTOR")
	return a == "" || slices.Contains(list, a)
}

func actor() string {
	if a := os.Getenv("KOMBINAT_ACTOR"); a != "" {
		return a
	}
	return "local"
}
