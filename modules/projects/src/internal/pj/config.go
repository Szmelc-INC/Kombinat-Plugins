// Package pj keeps one card per project: its folders, what agents may and must
// not do there, and the next step. Only a card the human confirmed is in force.
package pj

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
)

// Config mirrors config.default.toml; tests/projects.sh checks that both agree.
type Config struct {
	Enabled bool `json:"enabled"`
	Limits  struct {
		Projects int `json:"projects"`
	} `json:"limits"`
	Review struct {
		Hint bool `json:"hint"`
	} `json:"review"`
	Gates struct {
		HumanActors []string `json:"human_actors"`
	} `json:"gates"`
}

// failure is an error with a code from the closed list in MODULE.md.
type failure struct{ code, msg string }

func (f failure) Error() string { return f.msg }

func fail(code, format string, a ...any) error { return failure{code, fmt.Sprintf(format, a...)} }

var exitCodes = map[string]int{"internal": 1, "invalid": 2, "not_found": 4, "config": 5, "conflict": 6, "forbidden": 7}

func codeOf(err error) string {
	var f failure
	if errors.As(err, &f) {
		return f.code
	}
	return "internal"
}

func loadConfig() (Config, error) {
	var c Config
	c.Limits.Projects = 60
	c.Review.Hint = true
	c.Gates.HumanActors = []string{"cli", "web", "tui"}
	if raw := os.Getenv("KOMBINAT_CONFIG"); raw != "" {
		if err := json.Unmarshal([]byte(raw), &c); err != nil {
			return c, fail("config", "KOMBINAT_CONFIG: %v", err)
		}
	}
	if c.Limits.Projects < 1 || c.Limits.Projects > 200 {
		return c, fail("config", "limits.projects must be 1 to 200")
	}
	return c, nil
}

// actor is who asks. Only the core sets KOMBINAT_ACTOR, so a run by hand
// without the core counts as the human.
func actor() string {
	if a := os.Getenv("KOMBINAT_ACTOR"); a != "" {
		return a
	}
	return "cli"
}

func (c Config) human() bool {
	return os.Getenv("KOMBINAT_ACTOR") == "" || slices.Contains(c.Gates.HumanActors, actor())
}
