// Package ak asks several agents of the fleet the same question through the
// worker and keeps their answers. It never runs an agent itself.
package ak

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path"
	"regexp"
	"strings"
)

// Config mirrors config.default.toml; tests/ask.sh checks that both agree.
type Config struct {
	Enabled bool `json:"enabled"`
	Ask     struct {
		MaxAgents      int `json:"max_agents"`
		PromptMaxBytes int `json:"prompt_max_bytes"`
	} `json:"ask"`
	Wait struct {
		Seconds int `json:"seconds"`
	} `json:"wait"`
	History struct {
		Keep int `json:"keep"`
	} `json:"history"`
	Sharing struct {
		Marked   []string `json:"marked"`
		Unmarked []string `json:"unmarked"`
	} `json:"sharing"`
	Modules struct {
		Fleet  string `json:"fleet"`
		Worker string `json:"worker"`
	} `json:"modules"`
}

// maxWait keeps a waiting run clear of the core's limit of 30 seconds, with
// room for the last look at the worker.
const maxWait = 24

var nameRe = regexp.MustCompile(`^[a-z][a-z0-9]*(-[a-z0-9]+)*$`)

// failure is an error with a code from the closed list in MODULE.md.
type failure struct{ code, msg string }

func (f failure) Error() string { return f.msg }

func fail(code, format string, a ...any) error { return failure{code, fmt.Sprintf(format, a...)} }

// 3 is not here: it says that an agent has not answered yet.
var exitCodes = map[string]int{"internal": 1, "invalid": 2, "not_found": 4, "config": 5}

func codeOf(err error) string {
	var f failure
	if errors.As(err, &f) {
		return f.code
	}
	return "internal"
}

func loadConfig() (Config, error) {
	var c Config
	c.Ask.MaxAgents = 8
	c.Ask.PromptMaxBytes = 12000
	c.Wait.Seconds = 20
	c.History.Keep = 200
	c.Sharing.Marked = []string{}
	c.Sharing.Unmarked = []string{}
	c.Modules.Fleet = "fleet"
	c.Modules.Worker = "worker"
	if raw := os.Getenv("KOMBINAT_CONFIG"); raw != "" {
		if err := json.Unmarshal([]byte(raw), &c); err != nil {
			return c, fail("config", "KOMBINAT_CONFIG: %v", err)
		}
	}
	for _, r := range []struct {
		key         string
		v, min, max int
	}{
		{"ask.max_agents", c.Ask.MaxAgents, 1, 12},
		{"ask.prompt_max_bytes", c.Ask.PromptMaxBytes, 1, 60000},
		{"wait.seconds", c.Wait.Seconds, 1, maxWait},
		{"history.keep", c.History.Keep, 1, 2000},
	} {
		if r.v < r.min || r.v > r.max {
			return c, fail("config", "%s must be %d to %d", r.key, r.min, r.max)
		}
	}
	for key, list := range map[string][]string{"sharing.marked": c.Sharing.Marked, "sharing.unmarked": c.Sharing.Unmarked} {
		for _, p := range list {
			if _, err := path.Match(p, "x"); err != nil || p == "" {
				return c, fail("config", "%s: %q is not a name pattern", key, p)
			}
		}
	}
	for key, m := range map[string]string{"modules.fleet": c.Modules.Fleet, "modules.worker": c.Modules.Worker} {
		if !nameRe.MatchString(m) || m == "ask" {
			return c, fail("config", "%s: %q is not another module's name", key, m)
		}
	}
	return c, nil
}

func anyMatch(patterns []string, name string) bool {
	for _, p := range patterns {
		if ok, _ := path.Match(p, name); ok {
			return true
		}
	}
	return false
}

// Where a prompt goes, as far as the registry tells.
const (
	placeLocal    = "local"    // a model or a test program on this machine
	placeProvider = "provider" // a coding agent's own provider, under the human's account
	placeShared   = "shared"   // a third party that may keep the prompt or train on it
)

// placeOf judges one agent. The registry has no field for it, so everything
// that is not plainly local or a harness the human set up counts as shared.
func (c Config) placeOf(a fleetAgent) string {
	local := a.Kind == "test" || a.Kind == "local"
	switch {
	case anyMatch(c.Sharing.Marked, a.Name):
		return placeShared
	case anyMatch(c.Sharing.Unmarked, a.Name):
		if local {
			return placeLocal
		}
		return placeProvider
	case strings.HasPrefix(a.Source, "module:"):
		return placeShared
	case strings.HasSuffix(a.Model, "cloud"): // a local server passes these on
		return placeShared
	case local:
		return placeLocal
	case a.Kind == "harness":
		return placeProvider
	}
	return placeShared
}
