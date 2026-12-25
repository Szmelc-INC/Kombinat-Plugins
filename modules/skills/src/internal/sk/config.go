// Package sk is a read-only registry of SKILL.md files: the ones modules ship
// and the ones in directories the operator names. It never writes a skill.
package sk

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// Config mirrors config.default.toml; tests/skills.sh checks that both agree.
type Config struct {
	Enabled bool `json:"enabled"`
	Sources struct {
		Modules bool     `json:"modules"`
		Dirs    []string `json:"dirs"`
	} `json:"sources"`
	Limits struct {
		SkillBytes int `json:"skill_bytes"`
		Skills     int `json:"skills"`
	} `json:"limits"`
}

// failure is an error with a code from the closed list in MODULE.md.
type failure struct{ code, msg string }

func (f failure) Error() string { return f.msg }

func fail(code, format string, a ...any) error { return failure{code, fmt.Sprintf(format, a...)} }

var exitCodes = map[string]int{"internal": 1, "invalid": 2, "not_found": 3, "config": 5, "refused": 6}

func codeOf(err error) string {
	var f failure
	if errors.As(err, &f) {
		return f.code
	}
	return "internal"
}

// moduleSource is the source of the skills that modules ship.
const moduleSource = "module"

const maxDirs = 50

var sourceName = regexp.MustCompile(`^[a-z][a-z0-9-]{0,31}$`)

// source is one directory that holds FOLDER/SKILL.md files.
type source struct {
	Name string
	Path string
}

func loadConfig() (Config, []source, error) {
	var c Config
	c.Sources.Modules = true
	c.Sources.Dirs = []string{}
	c.Limits.SkillBytes = 256 << 10
	c.Limits.Skills = 1000
	if raw := os.Getenv("KOMBINAT_CONFIG"); raw != "" {
		if err := json.Unmarshal([]byte(raw), &c); err != nil {
			return c, nil, fail("config", "KOMBINAT_CONFIG: %v", err)
		}
	}
	if n := c.Limits.SkillBytes; n < 1024 || n > 512<<10 {
		return c, nil, fail("config", "limits.skill_bytes must be 1024 to 524288")
	}
	if n := c.Limits.Skills; n < 1 || n > 5000 {
		return c, nil, fail("config", "limits.skills must be 1 to 5000")
	}
	if len(c.Sources.Dirs) > maxDirs {
		return c, nil, fail("config", "sources.dirs holds more than %d directories", maxDirs)
	}
	var all []source
	if c.Sources.Modules {
		all = append(all, source{moduleSource, modulesDir()})
	}
	seen := map[string]bool{moduleSource: true}
	for _, d := range c.Sources.Dirs {
		name, dir, _ := strings.Cut(d, ":")
		switch {
		case !sourceName.MatchString(name) || !filepath.IsAbs(dir) || filepath.Clean(dir) != dir:
			return c, nil, fail("config", "sources.dirs: %q is not NAME:/absolute/path", d)
		case seen[name]:
			return c, nil, fail("config", "sources.dirs: the name %q is taken", name)
		}
		seen[name] = true
		all = append(all, source{name, dir})
	}
	return c, all, nil
}

// modulesDir is the directory this module lies in: a run starts in the
// module's own directory. "" when the program was started somewhere else.
func modulesDir() string {
	raw, err := os.ReadFile("module.json")
	if err != nil {
		return ""
	}
	var m struct {
		Name string `json:"name"`
	}
	dir, err := os.Getwd()
	if err != nil || json.Unmarshal(raw, &m) != nil || m.Name != "skills" {
		return ""
	}
	return filepath.Dir(dir)
}
