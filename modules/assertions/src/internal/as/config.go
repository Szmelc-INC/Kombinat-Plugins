// Package as checks named or declared assertions about this computer with
// plain code: true, false or unknown, with evidence that quotes no content.
package as

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
)

// Assertion is one statement about the world. Which fields count depends on Kind.
type Assertion struct {
	Name    string   `json:"name"`
	Kind    string   `json:"kind"`    // file, json, git, port or command
	Dir     string   `json:"dir"`     // config only: a directory of its own instead of the request's
	Path    string   `json:"path"`    // file, json: relative to the directory
	Matches string   `json:"matches"` // file: an RE2 pattern its content must match
	Clean   bool     `json:"clean"`   // git: nothing changed and nothing untracked
	Since   string   `json:"since"`   // git: a commit newer than this commit or time
	Port    int      `json:"port"`    // port: on loopback
	Command []string `json:"command"` // command, config only: argv, never a shell
	Seconds int      `json:"seconds"` // command, config only: its time limit
	Not     bool     `json:"not"`     // turns true and false round; unknown stays unknown

	matches *regexp.Regexp
	after   time.Time // Since as a time; zero when it is a commit
}

// Config mirrors config.default.toml; tests/assertions.sh checks that both agree.
type Config struct {
	Enabled    bool        `json:"enabled"`
	Assertions []Assertion `json:"assertions"`
	Paths      struct {
		Roots []string `json:"roots"`
		Deny  []string `json:"deny"`
	} `json:"paths"`
	Limits struct {
		FileMaxBytes   int `json:"file_max_bytes"`
		CommandSeconds int `json:"command_seconds"`
	} `json:"limits"`
	Gates struct {
		HumanActors []string `json:"human_actors"`
		StepActors  []string `json:"step_actors"`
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

// The core ends a run after 30 seconds, so everything here ends before that.
const (
	maxSeconds   = 25
	wholeRequest = 27 * time.Second
	maxPattern   = 1000
)

var (
	nameRE = regexp.MustCompile(`^[a-z][a-z0-9]*(-[a-z0-9]+)*$`)
	hashRE = regexp.MustCompile(`^[0-9a-f]{7,64}$`)
	kinds  = []string{"file", "json", "git", "port", "command"}
)

func loadConfig() (Config, error) {
	c := Config{Assertions: []Assertion{{Command: []string{}}}} // the empty entry of config.default.toml
	c.Paths.Roots, c.Paths.Deny = []string{}, []string{}
	c.Limits.FileMaxBytes, c.Limits.CommandSeconds = 1<<20, 20
	c.Gates.HumanActors = []string{"cli", "web", "tui"}
	c.Gates.StepActors = []string{"module:workflows"}
	if raw := os.Getenv("KOMBINAT_CONFIG"); raw != "" {
		if err := json.Unmarshal([]byte(raw), &c); err != nil {
			return c, fail("config", "KOMBINAT_CONFIG: %v", err)
		}
		// A typo in an assertion must not make it weaker without a word.
		var own struct {
			Assertions json.RawMessage `json:"assertions"`
		}
		var list []Assertion
		if err := json.Unmarshal([]byte(raw), &own); err != nil {
			return c, fail("config", "KOMBINAT_CONFIG: %v", err)
		}
		if own.Assertions != nil {
			if err := strict(own.Assertions, &list); err != nil {
				return c, fail("config", "assertions: %v", err)
			}
		}
	}
	if n := c.Limits.FileMaxBytes; n < 1024 || n > 16<<20 {
		return c, fail("config", "limits.file_max_bytes must be 1024 to %d", 16<<20)
	}
	if n := c.Limits.CommandSeconds; n < 1 || n > maxSeconds {
		return c, fail("config", "limits.command_seconds must be 1 to %d", maxSeconds)
	}
	for _, r := range c.Paths.Roots {
		if !filepath.IsAbs(r) || filepath.Clean(r) == "/" {
			return c, fail("config", "paths.roots: %q must be an absolute path and not /", r)
		}
	}
	for _, p := range c.Paths.Deny {
		if _, err := filepath.Match(p, "x"); err != nil || p == "" || strings.Contains(p, "/") {
			return c, fail("config", "paths.deny: %q must be a pattern for one name, without /", p)
		}
	}
	seen := map[string]bool{}
	for i := range c.Assertions {
		a := &c.Assertions[i]
		if a.empty() {
			continue
		}
		if !nameRE.MatchString(a.Name) || len(a.Name) > 64 {
			return c, fail("config", "assertions: the name %q must be lower-case words joined by hyphens, at most 64 characters", a.Name)
		}
		if seen[a.Name] {
			return c, fail("config", "assertions: %s is there twice", a.Name)
		}
		seen[a.Name] = true
		if err := a.check(); err != nil {
			return c, fail("config", "assertion %s: %v", a.Name, err)
		}
	}
	return c, nil
}

func strict(raw []byte, into any) error {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(into); err != nil {
		return err
	}
	if dec.More() {
		return errors.New("more than one JSON value")
	}
	return nil
}

// empty is the entry that only shows the keys.
func (a *Assertion) empty() bool {
	return a.Name == "" && a.Kind == "" && a.Path == "" && len(a.Command) == 0 && a.Port == 0 && !a.Clean && a.Since == ""
}

// check refuses what a kind does not read, so nothing is dropped without a word.
func (a *Assertion) check() error {
	if !slices.Contains(kinds, a.Kind) {
		return fail("invalid", "kind must be one of %s", strings.Join(kinds, ", "))
	}
	used := map[string]bool{"path": a.Path != "", "matches": a.Matches != "", "clean": a.Clean, "since": a.Since != "",
		"port": a.Port != 0, "command": len(a.Command) > 0, "seconds": a.Seconds != 0, "dir": a.Dir != ""}
	reads := map[string][]string{"file": {"path", "matches", "dir"}, "json": {"path", "dir"}, "git": {"clean", "since", "dir"},
		"port": {"port"}, "command": {"command", "seconds", "dir"}}[a.Kind]
	for _, f := range []string{"path", "matches", "clean", "since", "port", "command", "seconds", "dir"} {
		if used[f] && !slices.Contains(reads, f) {
			return fail("invalid", "a %s assertion does not use %s", a.Kind, f)
		}
	}
	if a.Dir != "" && (!filepath.IsAbs(a.Dir) || filepath.Clean(a.Dir) == "/") {
		return fail("invalid", "dir must be an absolute path and not /")
	}
	switch a.Kind {
	case "file", "json":
		if len(a.Path) > 1000 || strings.ContainsRune(a.Path, 0) || !filepath.IsLocal(a.Path) || filepath.Clean(a.Path) == "." {
			return fail("invalid", "path must name a file below the directory: relative and without a way out")
		}
		if len(a.Matches) > maxPattern {
			return fail("invalid", "matches: at most %d bytes", maxPattern)
		}
		if a.Matches != "" {
			re, err := regexp.Compile(a.Matches)
			if err != nil {
				return fail("invalid", "matches: %v", err)
			}
			a.matches = re
		}
	case "git":
		if !a.Clean && a.Since == "" {
			return fail("invalid", "a git assertion needs clean, since or both")
		}
		if a.Since != "" && !hashRE.MatchString(a.Since) {
			at, err := time.Parse(time.RFC3339, a.Since)
			if err != nil {
				return fail("invalid", "since must be a commit (7 to 64 hex digits) or a time like 2026-01-31T12:00:00Z")
			}
			a.after = at
		}
	case "port":
		if a.Port < 1 || a.Port > 65535 {
			return fail("invalid", "port must be 1 to 65535")
		}
	case "command":
		if len(a.Command) == 0 || a.Command[0] == "" || (strings.Contains(a.Command[0], "/") && !filepath.IsAbs(a.Command[0])) {
			return fail("invalid", "command must be argv: a program on PATH or an absolute path, then its arguments")
		}
		if a.Seconds < 0 || a.Seconds > maxSeconds {
			return fail("invalid", "seconds must be 1 to %d", maxSeconds)
		}
	}
	return nil
}

// human reports whether a person asks. Only the core sets KOMBINAT_ACTOR, so a
// run by hand without the core counts as the human.
func (c Config) human() bool {
	actor := os.Getenv("KOMBINAT_ACTOR")
	return actor == "" || slices.Contains(c.Gates.HumanActors, actor)
}

// trusted callers may declare an assertion in the request and run named commands.
func (c Config) trusted() bool {
	return c.human() || slices.Contains(c.Gates.StepActors, os.Getenv("KOMBINAT_ACTOR"))
}
