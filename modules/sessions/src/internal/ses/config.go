// Package ses reads the sessions of the coding agent on this machine from the
// files the agent keeps for itself. It never writes into those files.
package ses

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// Config mirrors config.default.toml; tests/sessions.sh checks that both agree.
type Config struct {
	Enabled bool `json:"enabled"`
	Sources struct {
		Dirs    []string `json:"dirs"`
		Windows bool     `json:"windows"`
	} `json:"sources"`
	History struct {
		Limit int `json:"limit"`
	} `json:"history"`
	Reader struct {
		PageEntries int `json:"page_entries"`
	} `json:"reader"`
	Watch struct {
		Seconds              int    `json:"seconds"`
		Notify               bool   `json:"notify"`
		FinishedAfterSeconds int    `json:"finished_after_seconds"`
		Module               string `json:"module"`
	} `json:"watch"`
	Lost struct {
		Keep int `json:"keep"`
		Days int `json:"days"`
	} `json:"lost"`
	Output struct {
		Locale string `json:"locale"`
	} `json:"output"`
	Gates struct {
		HumanActors []string `json:"human_actors"`
	} `json:"gates"`
}

// failure is an error with a code from the closed list in MODULE.md.
type failure struct{ code, msg string }

func (f failure) Error() string { return f.msg }

func fail(code, format string, a ...any) error { return failure{code, fmt.Sprintf(format, a...)} }

var exitCodes = map[string]int{"internal": 1, "invalid": 2, "not_found": 3, "config": 5, "forbidden": 7}

func codeOf(err error) string {
	var f failure
	if errors.As(err, &f) {
		return f.code
	}
	return "internal"
}

func loadConfig() (Config, error) {
	var c Config
	c.Sources.Dirs = []string{}
	c.Sources.Windows = true
	c.History.Limit = 300
	c.Reader.PageEntries = 80
	c.Watch.Seconds = 5
	c.Watch.Notify = true
	c.Watch.FinishedAfterSeconds = 30
	c.Watch.Module = "notifications"
	c.Lost.Keep = 20
	c.Lost.Days = 7
	c.Output.Locale = "en"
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
		{"history.limit", c.History.Limit, 1, 5000},
		{"reader.page_entries", c.Reader.PageEntries, 10, 500},
		{"watch.seconds", c.Watch.Seconds, 2, 3600},
		{"watch.finished_after_seconds", c.Watch.FinishedAfterSeconds, 0, 86400},
		{"lost.keep", c.Lost.Keep, 0, 200},
		{"lost.days", c.Lost.Days, 1, 90},
	} {
		if r.v < r.min || r.v > r.max {
			return c, fail("config", "%s must be %d to %d", r.key, r.min, r.max)
		}
	}
	for _, d := range c.Sources.Dirs {
		if !filepath.IsAbs(d) {
			return c, fail("config", "sources.dirs: %q is not an absolute path", d)
		}
	}
	if c.Output.Locale != "en" && c.Output.Locale != "pl" {
		return c, fail("config", "output.locale must be en or pl")
	}
	return c, nil
}

// human reports whether a person asks. Only the core sets KOMBINAT_ACTOR, so a
// run by hand without the core counts as the human.
func (c Config) human() bool {
	actor := os.Getenv("KOMBINAT_ACTOR")
	return actor == "" || slices.Contains(c.Gates.HumanActors, actor)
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
		s := all["module.sessions."+key]
		if s == "" {
			s = key
		}
		return strings.NewReplacer(vars...).Replace(s)
	}
}
