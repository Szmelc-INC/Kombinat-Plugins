// Package rv keeps what agents hand over for the human to look at: finished
// work with a picture before and after, and questions. The human accepts it,
// sends it back with places marked on the picture, or puts it off.
package rv

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// Config mirrors config.default.toml; tests/review.sh checks that both agree.
type Config struct {
	Enabled bool `json:"enabled"`
	Review  struct {
		LaterHours int `json:"later_hours"`
		MaxOpen    int `json:"max_open"`
		MaxMarks   int `json:"max_marks"`
	} `json:"review"`
	Pictures struct {
		MaxMB   int `json:"max_mb"`
		TotalMB int `json:"total_mb"`
	} `json:"pictures"`
	History struct {
		Keep int `json:"keep"`
	} `json:"history"`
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
	c.Review.LaterHours = 18
	c.Review.MaxOpen = 200
	c.Review.MaxMarks = 30
	c.Pictures.MaxMB = 12
	c.Pictures.TotalMB = 2000
	c.History.Keep = 200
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
		{"review.later_hours", c.Review.LaterHours, 1, 720},
		{"review.max_open", c.Review.MaxOpen, 1, 1000},
		{"review.max_marks", c.Review.MaxMarks, 1, 99},
		{"pictures.max_mb", c.Pictures.MaxMB, 1, 12},
		{"pictures.total_mb", c.Pictures.TotalMB, 50, 100000},
		{"history.keep", c.History.Keep, 0, 5000},
	} {
		if r.v < r.min || r.v > r.max {
			return c, fail("config", "%s must be %d to %d", r.key, r.min, r.max)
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
		s := all["module.review."+key]
		if s == "" {
			s = key
		}
		return strings.NewReplacer(vars...).Replace(s)
	}
}
