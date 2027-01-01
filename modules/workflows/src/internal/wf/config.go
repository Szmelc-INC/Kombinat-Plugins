// Package wf runs workflows: declarative definitions of agent steps, checks,
// bounded loops and human gates. It starts no program itself; agents run as
// jobs of the worker module, under the worker's own limits and stamps.
package wf

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

// Agents names who does the work: Text for steps that only read their prompt,
// Full for steps that work in the run's directory.
type Agents struct {
	Text string `json:"text,omitempty"`
	Full string `json:"full,omitempty"`
}

// Config mirrors config.default.toml; tests/workflows.sh checks that both agree.
type Config struct {
	Enabled bool   `json:"enabled"`
	Agents  Agents `json:"agents"`
	Modules struct {
		Worker        string `json:"worker"`
		Dispatcher    string `json:"dispatcher"`
		Notifications string `json:"notifications"`
		Assertions    string `json:"assertions"`
	} `json:"modules"`
	Engine struct {
		RecheckSeconds int `json:"recheck_seconds"`
	} `json:"engine"`
	Limits struct {
		MaxJobs        int `json:"max_jobs"`
		Parallel       int `json:"parallel"`
		PromptMaxBytes int `json:"prompt_max_bytes"`
		ValueMaxBytes  int `json:"value_max_bytes"`
		MaxDrafts      int `json:"max_drafts"`
		// UsageTries: how often in a row a step starts again by itself after a usage limit; 0 = never.
		UsageTries int `json:"usage_tries"`
	} `json:"limits"`
	Project struct {
		Folder string `json:"folder"`
	} `json:"project"`
	Keep struct {
		Runs int `json:"runs"`
	} `json:"keep"`
	Output struct {
		Locale string `json:"locale"`
	} `json:"output"`
	Gates struct {
		HumanActors []string `json:"human_actors"`
		TellActors  []string `json:"tell_actors"`
		// RunStamp: the human approves a whole run once, not each of its jobs (stamp.go).
		RunStamp bool `json:"run_stamp"`
	} `json:"gates"`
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

var (
	moduleRE = regexp.MustCompile(`^[a-z][a-z0-9]*(-[a-z0-9]+)*$`)
	folderRE = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.-]{0,63}$`)
	// agentRE also covers models and efforts; nothing that could read as a flag.
	agentRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:/@+-]{0,99}$`)
)

func loadConfig() (Config, error) {
	var c Config
	c.Agents = Agents{"auto", "auto"}
	c.Modules.Worker, c.Modules.Dispatcher, c.Modules.Notifications = "worker", "dispatcher", "notifications"
	c.Modules.Assertions = "assertions"
	c.Engine.RecheckSeconds = 30
	c.Limits.MaxJobs, c.Limits.Parallel = 200, 4
	c.Limits.PromptMaxBytes, c.Limits.ValueMaxBytes, c.Limits.MaxDrafts = 12000, 16000, 50
	c.Limits.UsageTries = 20
	c.Project.Folder = "_kombinat"
	c.Keep.Runs = 200
	c.Output.Locale = "en"
	c.Gates.HumanActors = []string{"cli", "web", "tui"}
	c.Gates.TellActors = []string{"web", "tui"}
	if raw := os.Getenv("KOMBINAT_CONFIG"); raw != "" {
		if err := json.Unmarshal([]byte(raw), &c); err != nil {
			return c, fail("config", "KOMBINAT_CONFIG: %v", err)
		}
	}
	for _, r := range []struct {
		key         string
		v, min, max int
	}{
		{"engine.recheck_seconds", c.Engine.RecheckSeconds, 5, 3600},
		{"limits.max_jobs", c.Limits.MaxJobs, 1, 1000},
		{"limits.parallel", c.Limits.Parallel, 1, 16},
		{"limits.prompt_max_bytes", c.Limits.PromptMaxBytes, 2000, 60000},
		{"limits.value_max_bytes", c.Limits.ValueMaxBytes, 1000, 60000},
		{"limits.max_drafts", c.Limits.MaxDrafts, 1, 1000},
		{"limits.usage_tries", c.Limits.UsageTries, 0, 50},
		{"keep.runs", c.Keep.Runs, 10, 5000},
	} {
		if r.v < r.min || r.v > r.max {
			return c, fail("config", "%s must be %d to %d", r.key, r.min, r.max)
		}
	}
	for _, r := range []struct {
		key, v string
		empty  bool
	}{
		{"modules.worker", c.Modules.Worker, false},
		{"modules.dispatcher", c.Modules.Dispatcher, true},
		{"modules.notifications", c.Modules.Notifications, true},
		{"modules.assertions", c.Modules.Assertions, true},
	} {
		if !moduleRE.MatchString(r.v) && (!r.empty || r.v != "") {
			return c, fail("config", "%s: %q is not a module name", r.key, r.v)
		}
	}
	if !agentRE.MatchString(c.Agents.Text) || !agentRE.MatchString(c.Agents.Full) {
		return c, fail("config", "agents.text and agents.full must be agent names or auto")
	}
	if !folderRE.MatchString(c.Project.Folder) {
		return c, fail("config", "project.folder must be one plain folder name")
	}
	if c.Output.Locale != "en" && c.Output.Locale != "pl" {
		return c, fail("config", "output.locale must be en or pl")
	}
	for _, a := range c.Gates.TellActors {
		if a == "" || strings.ContainsAny(a, " \t\n:") {
			return c, fail("config", "gates.tell_actors: %q is not a place the human works from; a module never is", a)
		}
	}
	return c, nil
}

func actor() string {
	if a := os.Getenv("KOMBINAT_ACTOR"); a != "" {
		return a
	}
	return "local"
}

// human reports whether a person asks. Only the core sets KOMBINAT_ACTOR, so a
// run by hand without the core counts as the human.
func (c Config) human() bool {
	a := os.Getenv("KOMBINAT_ACTOR")
	return a == "" || slices.Contains(c.Gates.HumanActors, a)
}

// texts reads the module's own language pack, English first.
func texts(locale string) func(key string, vars ...string) string {
	all := map[string]string{}
	for _, l := range []string{"en", locale} {
		if raw, err := os.ReadFile(filepath.Join("locales", l+".json")); err == nil {
			_ = json.Unmarshal(raw, &all)
		}
	}
	return func(key string, vars ...string) string {
		s := all["module.workflows."+key]
		if s == "" {
			s = key
		}
		return strings.NewReplacer(vars...).Replace(s)
	}
}
