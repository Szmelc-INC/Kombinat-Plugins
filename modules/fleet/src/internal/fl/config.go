// Package fl is the fleet module: the agent registry (configured, discovered
// and shipped by other modules), the commands each agent runs as, and views
// over the worker's jobs (probes, statistics, the allowance meter, who works
// now). The fleet runs no agent itself: every run goes through the worker over
// the module bus (DECISIONS.md 35, 41 and 42).
package fl

import (
	"encoding/json"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// Tiers in order of power.
var Tiers = []string{"read", "write", "exec"}

// Kinds of agents: a test double, a model on this machine, a model at a
// provider, or a CLI with its own agent loop.
var Kinds = []string{"test", "local", "api", "harness"}

// Accesses: read keeps the agent's tools off; full turns them on and is
// always tier exec, so every job waits for a human stamp.
var Accesses = []string{"read", "full"}

// Drivers are the adapters shipped in adapters/; "" means a raw command.
var Drivers = []string{"echo", "claude", "codex", "gemini", "ollama"}

var (
	nameRe    = regexp.MustCompile(`^[a-z][a-z0-9]*(-[a-z0-9]+)*$`)
	labelRe   = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)
	envNameRe = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
	// valueRe is what a model or effort may look like: no leading "-" (a flag),
	// no spaces, quotes or "=". The adapters check it again.
	valueRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:/@+-]{0,127}$`)
	// secretNameRe marks variable names that look like they hold a secret.
	secretNameRe = regexp.MustCompile(`(?i)(token|secret|passw|api_?key|private|credential|auth)`)
	capRe        = regexp.MustCompile(`^([A-Za-z0-9][A-Za-z0-9._-]{0,63})=([0-9]{1,6})/([0-9]{1,7})$`)
)

// Spec is one agent as configured, discovered or shipped by a module.
type Spec struct {
	Name           string   `json:"name"`
	Description    string   `json:"description"`
	Kind           string   `json:"kind"`
	Driver         string   `json:"driver"`
	Model          string   `json:"model"`
	Effort         string   `json:"effort"`
	Access         string   `json:"access"`
	Command        []string `json:"command"`
	Tier           string   `json:"tier"`
	TimeoutSeconds int      `json:"timeout_seconds"`
	PassEnv        []string `json:"pass_env"`
	Pool           string   `json:"pool"`
	// Models and Efforts are the values a job may pick instead of Model and
	// Effort (the worker's --model and --effort); empty = none.
	Models  []string `json:"models"`
	Efforts []string `json:"efforts"`
}

// Cap is a per-pool job cap of the allowance meter; 0 means no cap.
type Cap struct {
	Pool    string `json:"pool"`
	PerHour int    `json:"per_hour"`
	PerDay  int    `json:"per_day"`
}

// Config mirrors config.default.toml.
type Config struct {
	Registry struct {
		Disabled    []string `json:"disabled"`
		AdaptersDir string   `json:"adapters_dir"`
	} `json:"registry"`
	Sources struct {
		Modules []string `json:"modules"`
	} `json:"sources"`
	Discover struct {
		Harnesses []string `json:"harnesses"`
		OllamaURL string   `json:"ollama_url"`
		TimeoutMS int      `json:"timeout_ms"`
	} `json:"discover"`
	Probe struct {
		Prompt string `json:"prompt"`
		Expect string `json:"expect"`
		Keep   int    `json:"keep"`
	} `json:"probe"`
	Stats struct {
		Days      int `json:"days"`
		MaxEvents int `json:"max_events"`
	} `json:"stats"`
	Meter struct {
		Caps            []string `json:"caps"`
		CooldownMinutes int      `json:"cooldown_minutes"`
		LimitPattern    string   `json:"limit_pattern"`
		LowRatio        float64  `json:"low_ratio"`
	} `json:"meter"`
	Gates struct {
		ScanActors []string `json:"scan_actors"`
	} `json:"gates"`
	Agents []Spec `json:"agents"`

	caps    map[string]Cap
	limitRe *regexp.Regexp
}

// Defaults returns the values of config.default.toml.
func Defaults() Config {
	var c Config
	c.Registry.Disabled, c.Registry.AdaptersDir = []string{}, ""
	c.Sources.Modules = []string{}
	c.Discover.Harnesses = []string{"claude", "codex", "gemini"}
	c.Discover.OllamaURL, c.Discover.TimeoutMS = "http://127.0.0.1:11434", 1500
	c.Probe.Prompt, c.Probe.Expect, c.Probe.Keep = "Answer with one word: READY.", "READY", 200
	c.Stats.Days, c.Stats.MaxEvents = 30, 5000
	c.Meter.Caps, c.Meter.CooldownMinutes = []string{}, 30
	c.Meter.LimitPattern = `(?i)(rate.?limit|quota|too many requests|usage limit|\b429\b)`
	c.Meter.LowRatio = 0.75
	c.Gates.ScanActors = []string{"cli", "web", "tui"}
	c.Agents = []Spec{{Name: "echo", Description: "Test agent: answers with its prompt.", Kind: "test",
		Driver: "echo", Model: "", Effort: "", Access: "read", Command: []string{}, Tier: "read",
		TimeoutSeconds: 60, PassEnv: []string{}, Pool: "echo", Models: []string{}, Efforts: []string{}}}
	return c
}

// LoadConfig merges KOMBINAT_CONFIG (JSON) over the defaults and checks it.
func LoadConfig(raw string) (Config, error) {
	c := Defaults()
	if strings.TrimSpace(raw) != "" {
		// A list given in the config replaces the default one whole.
		c.Agents = nil
		if err := json.Unmarshal([]byte(raw), &c); err != nil {
			return c, fail(exitConfig, "KOMBINAT_CONFIG: %v", err)
		}
		if c.Agents == nil {
			c.Agents = Defaults().Agents
		}
	}
	return c, c.check()
}

func (c *Config) check() error {
	bad := func(key, format string, a ...any) error {
		return fail(exitConfig, "config %s: %s", key, fmt.Sprintf(format, a...))
	}
	for _, n := range c.Registry.Disabled {
		if !nameRe.MatchString(n) {
			return bad("registry.disabled", "%q is not a kebab-case agent name", n)
		}
	}
	if d := c.Registry.AdaptersDir; d != "" && !strings.HasPrefix(d, "/") {
		return bad("registry.adapters_dir", "%q must be an absolute path or empty", d)
	}
	for _, m := range c.Sources.Modules {
		if !nameRe.MatchString(m) || m == "fleet" {
			return bad("sources.modules", "%q is not another module's kebab-case name", m)
		}
	}
	for _, h := range c.Discover.Harnesses {
		if !slices.Contains(Drivers, h) || h == "echo" || h == "ollama" {
			return bad("discover.harnesses", "%q is not one of claude, codex, gemini", h)
		}
	}
	if u := c.Discover.OllamaURL; u != "" && !loopbackURL(u) {
		return bad("discover.ollama_url", "%q must be an http URL on 127.0.0.1, ::1 or localhost, or empty", u)
	}
	if t := c.Discover.TimeoutMS; t < 100 || t > 30000 {
		return bad("discover.timeout_ms", "%d is outside 100-30000", t)
	}
	if p := c.Probe.Prompt; strings.TrimSpace(p) == "" || len(p) > 2000 {
		return bad("probe.prompt", "must be 1-2000 bytes")
	}
	if e := c.Probe.Expect; strings.TrimSpace(e) == "" || len(e) > 200 {
		return bad("probe.expect", "must be 1-200 bytes")
	}
	if k := c.Probe.Keep; k < 1 || k > 10000 {
		return bad("probe.keep", "%d is outside 1-10000", k)
	}
	if d := c.Stats.Days; d < 1 || d > 365 {
		return bad("stats.days", "%d is outside 1-365", d)
	}
	if m := c.Stats.MaxEvents; m < 100 || m > 100000 {
		return bad("stats.max_events", "%d is outside 100-100000", m)
	}
	c.caps = map[string]Cap{}
	for _, s := range c.Meter.Caps {
		m := capRe.FindStringSubmatch(s)
		if m == nil {
			return bad("meter.caps", "%q is not POOL=PER_HOUR/PER_DAY", s)
		}
		if _, dup := c.caps[m[1]]; dup {
			return bad("meter.caps", "pool %q is listed twice", m[1])
		}
		h, _ := strconv.Atoi(m[2])
		d, _ := strconv.Atoi(m[3])
		c.caps[m[1]] = Cap{Pool: m[1], PerHour: h, PerDay: d}
	}
	if m := c.Meter.CooldownMinutes; m < 0 || m > 10080 {
		return bad("meter.cooldown_minutes", "%d is outside 0-10080", m)
	}
	re, err := regexp.Compile(c.Meter.LimitPattern)
	if err != nil || c.Meter.LimitPattern == "" {
		return bad("meter.limit_pattern", "not a non-empty RE2 pattern")
	}
	c.limitRe = re
	if r := c.Meter.LowRatio; r <= 0 || r > 1 {
		return bad("meter.low_ratio", "%g is outside (0, 1]", r)
	}
	for _, a := range c.Gates.ScanActors {
		if !nameRe.MatchString(a) {
			return bad("gates.scan_actors", "%q is not a kebab-case actor", a)
		}
	}
	seen := map[string]bool{}
	for i := range c.Agents {
		a := &c.Agents[i]
		if err := a.normalize(); err != nil {
			return bad(fmt.Sprintf("agents[%d]", i), "%v", err)
		}
		if seen[a.Name] {
			return bad("agents", "%q is listed twice", a.Name)
		}
		seen[a.Name] = true
	}
	return nil
}

// normalize fills defaults and checks one agent spec.
func (a *Spec) normalize() error {
	if !nameRe.MatchString(a.Name) {
		return fmt.Errorf("name %q must be kebab-case", a.Name)
	}
	if len(a.Description) > 300 {
		return fmt.Errorf("%s: description is longer than 300 bytes", a.Name)
	}
	if a.Kind == "" {
		a.Kind = "harness"
		if a.Driver == "echo" {
			a.Kind = "test"
		} else if a.Driver == "ollama" {
			a.Kind = "local"
		}
	}
	if !slices.Contains(Kinds, a.Kind) {
		return fmt.Errorf("%s: kind %q is not one of %s", a.Name, a.Kind, strings.Join(Kinds, ", "))
	}
	if a.Access == "" {
		a.Access = "read"
	}
	if !slices.Contains(Accesses, a.Access) {
		return fmt.Errorf("%s: access %q is not read or full", a.Name, a.Access)
	}
	if !slices.Contains(Tiers, a.Tier) {
		return fmt.Errorf("%s: tier %q is not one of read, write, exec", a.Name, a.Tier)
	}
	if a.Access == "full" && a.Tier != "exec" {
		return fmt.Errorf("%s: access full needs tier exec, so every job waits for a stamp", a.Name)
	}
	if a.Command == nil {
		a.Command = []string{}
	}
	switch {
	case a.Driver == "" && len(a.Command) == 0:
		return fmt.Errorf("%s: set a driver (%s) or a command", a.Name, strings.Join(Drivers, ", "))
	case a.Driver != "" && len(a.Command) > 0:
		return fmt.Errorf("%s: a driver and a command exclude each other", a.Name)
	case a.Driver != "" && !slices.Contains(Drivers, a.Driver):
		return fmt.Errorf("%s: driver %q is not one of %s", a.Name, a.Driver, strings.Join(Drivers, ", "))
	case a.Access == "full" && (a.Driver == "" || a.Driver == "echo" || a.Driver == "ollama"):
		return fmt.Errorf("%s: access full needs a driver with tools (claude, codex, gemini)", a.Name)
	}
	for _, arg := range a.Command {
		if arg == "" || strings.ContainsRune(arg, 0) {
			return fmt.Errorf("%s: command has an empty or NUL argument", a.Name)
		}
	}
	if a.Driver == "ollama" && a.Model == "" {
		return fmt.Errorf("%s: the ollama driver needs a model", a.Name)
	}
	for k, v := range map[string]string{"model": a.Model, "effort": a.Effort} {
		if v != "" && !valueRe.MatchString(v) {
			return fmt.Errorf("%s: %s %q must be letters, digits and ._:/@+- and not start with -", a.Name, k, v)
		}
		if v != "" && a.Driver == "" {
			return fmt.Errorf("%s: %s needs a driver; put it in the command instead", a.Name, k)
		}
	}
	for k, list := range map[string]*[]string{"models": &a.Models, "efforts": &a.Efforts} {
		if *list == nil {
			*list = []string{}
		}
		if len(*list) > 0 && a.Driver == "" {
			return fmt.Errorf("%s: %s needs a driver; a command agent takes no per-job values", a.Name, k)
		}
		if len(*list) > 32 {
			return fmt.Errorf("%s: %s holds %d values, more than 32", a.Name, k, len(*list))
		}
		seen := map[string]bool{}
		for _, v := range *list {
			if !valueRe.MatchString(v) {
				return fmt.Errorf("%s: %s value %q must be letters, digits and ._:/@+- and not start with -", a.Name, k, v)
			}
			if seen[v] {
				return fmt.Errorf("%s: %s names %q twice", a.Name, k, v)
			}
			seen[v] = true
		}
	}
	if a.TimeoutSeconds < 0 || a.TimeoutSeconds > 86400 {
		return fmt.Errorf("%s: timeout_seconds %d is outside 0-86400", a.Name, a.TimeoutSeconds)
	}
	if a.PassEnv == nil {
		a.PassEnv = []string{}
	}
	for _, e := range a.PassEnv {
		if !envNameRe.MatchString(e) || e == "PATH" || strings.HasPrefix(e, "KOMBINAT_") || secretNameRe.MatchString(e) {
			return fmt.Errorf("%s: pass_env %q is refused (PATH, KOMBINAT_* and secret-shaped names)", a.Name, e)
		}
	}
	if a.Pool == "" {
		a.Pool = a.Driver
		if a.Pool == "" {
			a.Pool = baseName(a.Command[0])
		}
	}
	if !labelRe.MatchString(a.Pool) {
		return fmt.Errorf("%s: pool %q must be letters, digits and ._-", a.Name, a.Pool)
	}
	return nil
}

func baseName(p string) string {
	if i := strings.LastIndexByte(p, '/'); i >= 0 {
		p = p[i+1:]
	}
	return p
}

func loopbackURL(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "http" || u.User != nil || u.Opaque != "" {
		return false
	}
	switch u.Hostname() {
	case "127.0.0.1", "::1", "localhost":
		return true
	}
	return false
}

// CapOf is the meter cap of a pool, zero when none is set.
func (c *Config) CapOf(pool string) Cap {
	if k, ok := c.caps[pool]; ok {
		return k
	}
	return Cap{Pool: pool}
}
