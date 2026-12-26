// Package sw manages the skills of one coding agent (Claude Code) on this
// machine: it lists and reads them, installs, edits and removes them for the
// human alone, and keeps drafts of new ones written from past sessions.
package sw

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

// Config mirrors config.default.toml; tests/skill-workshop.sh checks that both agree.
type Config struct {
	Enabled bool `json:"enabled"`
	Sources struct {
		Dirs     []string `json:"dirs"`
		Windows  bool     `json:"windows"`
		Projects bool     `json:"projects"`
	} `json:"sources"`
	Limits struct {
		Files  int `json:"files"`
		Megas  int `json:"megabytes"`
		Listed int `json:"listed"`
	} `json:"limits"`
	Draft struct {
		Agent          string `json:"agent"`
		PromptMaxBytes int    `json:"prompt_max_bytes"`
	} `json:"draft"`
	Sharing struct {
		Allow    bool     `json:"allow"`
		Marked   []string `json:"marked"`
		Unmarked []string `json:"unmarked"`
	} `json:"sharing"`
	Modules struct {
		Sessions string `json:"sessions"`
		Fleet    string `json:"fleet"`
		Worker   string `json:"worker"`
	} `json:"modules"`
	Gates struct {
		HumanActors []string `json:"human_actors"`
	} `json:"gates"`
}

// failure is an error with a code from the closed list in MODULE.md.
type failure struct{ code, msg string }

func (f failure) Error() string { return f.msg }

func fail(code, format string, a ...any) error { return failure{code, fmt.Sprintf(format, a...)} }

var exitCodes = map[string]int{"internal": 1, "invalid": 2, "not_found": 3, "conflict": 4, "config": 5, "refused": 6, "forbidden": 7}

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
	c.Sources.Dirs = []string{}
	c.Sources.Windows = true
	c.Sources.Projects = true
	c.Limits.Files = 200
	c.Limits.Megas = 50
	c.Limits.Listed = 1000
	c.Draft.Agent = "claude"
	c.Draft.PromptMaxBytes = 12000
	c.Sharing.Marked = []string{}
	c.Sharing.Unmarked = []string{}
	c.Modules.Sessions = "sessions"
	c.Modules.Fleet = "fleet"
	c.Modules.Worker = "worker"
	c.Gates.HumanActors = []string{"cli", "web", "tui"}
	if raw := os.Getenv("KOMBINAT_CONFIG"); raw != "" {
		if err := json.Unmarshal([]byte(raw), &c); err != nil {
			return c, fail("config", "KOMBINAT_CONFIG: %v", err)
		}
	}
	for _, r := range []struct {
		key         string
		v, min, max int
	}{
		{"limits.files", c.Limits.Files, 1, 5000},
		{"limits.megabytes", c.Limits.Megas, 1, 500},
		{"limits.listed", c.Limits.Listed, 1, 5000},
		{"draft.prompt_max_bytes", c.Draft.PromptMaxBytes, 6000, 60000},
	} {
		if r.v < r.min || r.v > r.max {
			return c, fail("config", "%s must be %d to %d", r.key, r.min, r.max)
		}
	}
	for _, d := range c.Sources.Dirs {
		if !filepath.IsAbs(d) || filepath.Clean(d) != d {
			return c, fail("config", "sources.dirs: %q is not a clean absolute path", d)
		}
	}
	if c.Draft.Agent != "" && !moduleName.MatchString(c.Draft.Agent) {
		return c, fail("config", "draft.agent: %q is not an agent's name", c.Draft.Agent)
	}
	for key, list := range map[string][]string{"sharing.marked": c.Sharing.Marked, "sharing.unmarked": c.Sharing.Unmarked} {
		for _, p := range list {
			if _, err := path.Match(p, "x"); err != nil || p == "" {
				return c, fail("config", "%s: %q is not a name pattern", key, p)
			}
		}
	}
	for key, m := range map[string]string{"modules.sessions": c.Modules.Sessions, "modules.fleet": c.Modules.Fleet, "modules.worker": c.Modules.Worker} {
		if !moduleName.MatchString(m) || m == "skill-workshop" {
			return c, fail("config", "%s: %q is not another module's name", key, m)
		}
	}
	return c, nil
}

// human reports whether a person asks. Only the core sets KOMBINAT_ACTOR, so a
// run by hand without the core counts as the human.
func (c Config) human() bool {
	actor := os.Getenv("KOMBINAT_ACTOR")
	return actor == "" || slices.Contains(c.Gates.HumanActors, actor)
}

func anyMatch(patterns []string, name string) bool {
	return slices.ContainsFunc(patterns, func(p string) bool { ok, _ := path.Match(p, name); return ok })
}

// Where a prompt goes, as far as the registry of agents tells.
const (
	placeLocal    = "local"    // a model or a test program on this machine
	placeProvider = "provider" // a coding agent's own provider, under the human's account
	placeShared   = "shared"   // a third party that may keep the prompt or train on it
)

// placeOf judges one agent. Only one that the fleet lists with shares_prompts
// = false can be anything but shared; a missing field says nothing. Of those,
// what is not plainly local or a harness the human set up still counts as shared.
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
	case a.Shares == nil || *a.Shares, strings.HasPrefix(a.Source, "module:"), strings.HasSuffix(a.Model, "cloud"):
		return placeShared
	case local:
		return placeLocal
	case a.Kind == "harness":
		return placeProvider
	}
	return placeShared
}
