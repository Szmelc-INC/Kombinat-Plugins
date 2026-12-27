// Package pr is the proposals module: a list of proposals that only the human
// decides on, the history of those decisions, and a proposer that packs capped
// digests of the machine into a prompt, hands it to an agent through the
// worker and keeps the valid proposals of its answer (DECISIONS.md 44).
package pr

import (
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"
)

var (
	nameRe   = regexp.MustCompile(`^[a-z][a-z0-9]*(-[a-z0-9]+)*$`)
	valueRe  = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:/@+-]{0,127}$`)
	actorRe  = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:@-]{0,63}$`)
	tierList = []string{"read", "write", "exec"}
	modes    = []string{"head", "tail", "headings"}
)

// Category is one entry of the closed list a proposal is filed under.
type Category struct {
	Name        string `json:"name"`
	Description string `json:"description"`
}

// FileSource is one configured file (or glob) the pack reads.
type FileSource struct {
	Path     string `json:"path"`
	Mode     string `json:"mode"`
	MaxBytes int    `json:"max_bytes"`
}

// Config mirrors config.default.toml.
type Config struct {
	Proposer struct {
		Agent        string `json:"agent"`
		Model        string `json:"model"`
		Effort       string `json:"effort"`
		Count        int    `json:"count"`
		Language     string `json:"language"`
		EveryHours   int    `json:"every_hours"`
		MaxOpen      int    `json:"max_open"`
		Lenses       int    `json:"lenses"`
		Seed         int64  `json:"seed"`
		StaleMinutes int    `json:"stale_minutes"`
	} `json:"proposer"`
	Modules struct {
		Worker string `json:"worker"`
		Fleet  string `json:"fleet"`
		Tasks  string `json:"tasks"`
	} `json:"modules"`
	Gates struct {
		HumanActors []string `json:"human_actors"`
		RunActors   []string `json:"run_actors"`
		AgentTiers  []string `json:"agent_tiers"`
	} `json:"gates"`
	Pack struct {
		MaxBytes          int          `json:"max_bytes"`
		Feedback          int          `json:"feedback"`
		Modules           bool         `json:"modules"`
		Tasks             int          `json:"tasks"`
		LogDays           int          `json:"log_days"`
		LogRecent         int          `json:"log_recent"`
		LogMaxEvents      int          `json:"log_max_events"`
		Files             []FileSource `json:"files"`
		ProjectRoots      []string     `json:"project_roots"`
		ProjectsRecent    int          `json:"projects_recent"`
		ProjectsForgotten int          `json:"projects_forgotten"`
		ProjectsMax       int          `json:"projects_max"`
		Deny              []string     `json:"deny"`
	} `json:"pack"`
	Keep struct {
		Runs    int `json:"runs"`
		History int `json:"history"`
	} `json:"keep"`
	Categories  []Category `json:"categories"`
	LensesList  []string   `json:"lenses"`
	categoryMap map[string]bool
}

// Defaults returns the values of config.default.toml.
func Defaults() Config {
	var c Config
	p := &c.Proposer
	p.Agent, p.Model, p.Effort, p.Count, p.Language = "claude", "", "", 6, "English"
	p.EveryHours, p.MaxOpen, p.Lenses, p.Seed, p.StaleMinutes = 0, 30, 3, 0, 30
	c.Modules.Worker, c.Modules.Fleet, c.Modules.Tasks = "worker", "fleet", "tasks"
	c.Gates.HumanActors = []string{"cli", "web", "tui"}
	c.Gates.RunActors = []string{"cli", "web", "tui", "core:schedule"}
	c.Gates.AgentTiers = []string{"read"}
	k := &c.Pack
	k.MaxBytes, k.Feedback, k.Modules, k.Tasks = 12000, 40, true, 40
	k.LogDays, k.LogRecent, k.LogMaxEvents = 7, 30, 2000
	k.Files = []FileSource{
		{Path: "README.md", Mode: "head", MaxBytes: 1500},
		{Path: "DECISIONS.md", Mode: "headings", MaxBytes: 2500},
	}
	k.ProjectRoots, k.Deny = []string{}, []string{}
	k.ProjectsRecent, k.ProjectsForgotten, k.ProjectsMax = 5, 3, 40
	c.Keep.Runs, c.Keep.History = 200, 5000
	c.Categories = []Category{
		{"upkeep", "Repairs and tidying: broken things, loose ends, old debt."},
		{"improve", "A better version of something already in use."},
		{"build", "Something that does not exist yet and should."},
		{"automate", "A recurring manual step handed to a script, a schedule or an agent."},
		{"research", "A question worth answering with evidence before anyone builds."},
		{"learn", "Practice that grows the human's skills and leaves a result to show."},
		{"security", "Protecting the machine and the work, or studying how attacks work."},
		{"art", "Work whose point is the experience: visual, sonic, written or generative."},
		{"concept", "A way of thinking about the setup: a principle, a model, a what-if."},
		{"wild", "An odd or oversized bet that might not work and might be great."},
	}
	c.LensesList = []string{
		"Which number in the data is quietly getting worse, and what would stop it?",
		"What would a newcomer find most confusing here, and how could it explain itself?",
		"Read the data as if it belonged to a stranger: what would you advise them first?",
		"Where does work queue up or stall, and what would unblock it?",
		"Look for two things that do almost the same job and propose merging them.",
		"Name a habit in the data that could become a ritual or a game.",
		"What breaks silently today, and how would anyone notice?",
		"Turn a recent mistake or failure in the data into a guard that prevents it next time.",
		"What would be worth measuring that nobody measures yet?",
		"Borrow a practice from a completely different field (cooking, music, sport, gardening) and apply it here.",
		"Find the smallest experiment that would settle an open question in the data.",
		"Imagine this machine is gone tomorrow: what is lost, and what would have saved it?",
	}
	return c
}

// LoadConfig merges the core's JSON config over the defaults. A list given in
// the config replaces the default one whole.
func LoadConfig(raw string) (Config, error) {
	c := Defaults()
	if strings.TrimSpace(raw) != "" {
		c.Categories, c.LensesList, c.Pack.Files = nil, nil, nil
		if err := json.Unmarshal([]byte(raw), &c); err != nil {
			return c, fail(exitConfig, "KOMBINAT_CONFIG: %v", err)
		}
		d := Defaults()
		if c.Categories == nil {
			c.Categories = d.Categories
		}
		if c.LensesList == nil {
			c.LensesList = d.LensesList
		}
		if c.Pack.Files == nil {
			c.Pack.Files = d.Pack.Files
		}
	}
	return c, c.check()
}

func (c *Config) check() error {
	bad := func(key, format string, a ...any) error {
		return fail(exitConfig, "config %s: %s", key, fmt.Sprintf(format, a...))
	}
	rng := func(key string, v, lo, hi int) error {
		if v < lo || v > hi {
			return bad(key, "%d is outside %d–%d", v, lo, hi)
		}
		return nil
	}
	p := &c.Proposer
	if !nameRe.MatchString(p.Agent) {
		return bad("proposer.agent", "%q is not a kebab-case agent name", p.Agent)
	}
	for k, v := range map[string]string{"proposer.model": p.Model, "proposer.effort": p.Effort} {
		if v != "" && !valueRe.MatchString(v) {
			return bad(k, "%q is not a plain value", v)
		}
	}
	if l := strings.TrimSpace(p.Language); l == "" || len(l) > 40 || strings.ContainsAny(l, "\n\r<>") {
		return bad("proposer.language", "want a language name of 1–40 bytes")
	}
	for _, r := range []struct {
		k         string
		v, lo, hi int
	}{
		{"proposer.count", p.Count, 1, 20}, {"proposer.every_hours", p.EveryHours, 0, 720},
		{"proposer.max_open", p.MaxOpen, 1, 10000}, {"proposer.lenses", p.Lenses, 0, 10},
		{"proposer.stale_minutes", p.StaleMinutes, 1, 1440},
		{"pack.max_bytes", c.Pack.MaxBytes, 2000, 1 << 20}, {"pack.feedback", c.Pack.Feedback, 0, 500},
		{"pack.tasks", c.Pack.Tasks, 0, 500}, {"pack.log_days", c.Pack.LogDays, 0, 365},
		{"pack.log_recent", c.Pack.LogRecent, 0, 500}, {"pack.log_max_events", c.Pack.LogMaxEvents, 0, 100000},
		{"pack.projects_recent", c.Pack.ProjectsRecent, 0, 50}, {"pack.projects_forgotten", c.Pack.ProjectsForgotten, 0, 50},
		{"pack.projects_max", c.Pack.ProjectsMax, 0, 1000},
		{"keep.runs", c.Keep.Runs, 1, 100000}, {"keep.history", c.Keep.History, 100, 1000000},
	} {
		if err := rng(r.k, r.v, r.lo, r.hi); err != nil {
			return err
		}
	}
	if p.Seed < 0 {
		return bad("proposer.seed", "want 0 (random) or a positive number")
	}
	for k, v := range map[string]string{"modules.worker": c.Modules.Worker, "modules.fleet": c.Modules.Fleet, "modules.tasks": c.Modules.Tasks} {
		if v != "" && (!nameRe.MatchString(v) || v == "proposals") {
			return bad(k, "%q is not another module's kebab-case name", v)
		}
	}
	if c.Modules.Worker == "" {
		return bad("modules.worker", "the proposer runs only through the worker; it cannot be empty")
	}
	for k, list := range map[string][]string{"gates.human_actors": c.Gates.HumanActors, "gates.run_actors": c.Gates.RunActors} {
		for _, a := range list {
			if !actorRe.MatchString(a) {
				return bad(k, "%q is not an actor name", a)
			}
		}
	}
	if len(c.Gates.AgentTiers) == 0 {
		return bad("gates.agent_tiers", "name at least one tier")
	}
	for _, t := range c.Gates.AgentTiers {
		if !slices.Contains(tierList, t) {
			return bad("gates.agent_tiers", "%q is not one of %s", t, strings.Join(tierList, ", "))
		}
	}
	if len(c.Pack.Files) > 50 {
		return bad("pack.files", "at most 50 entries")
	}
	for i, f := range c.Pack.Files {
		key := fmt.Sprintf("pack.files[%d]", i)
		if strings.TrimSpace(f.Path) == "" || len(f.Path) > 400 || strings.ContainsAny(f.Path, "\n\r\x00") {
			return bad(key, "want a path of 1–400 bytes")
		}
		if f.Mode == "" {
			c.Pack.Files[i].Mode = "head"
		} else if !slices.Contains(modes, f.Mode) {
			return bad(key, "mode %q is not one of %s", f.Mode, strings.Join(modes, ", "))
		}
		if f.MaxBytes == 0 {
			c.Pack.Files[i].MaxBytes = 2000
		} else if err := rng(key+".max_bytes", f.MaxBytes, 100, 1<<20); err != nil {
			return err
		}
	}
	for _, r := range c.Pack.ProjectRoots {
		if strings.TrimSpace(r) == "" || len(r) > 400 || !(strings.HasPrefix(r, "/") || strings.HasPrefix(r, "~/")) {
			return bad("pack.project_roots", "%q must be absolute or start with ~/", r)
		}
	}
	for _, d := range c.Pack.Deny {
		if strings.TrimSpace(d) == "" || len(d) > 200 {
			return bad("pack.deny", "want patterns of 1–200 bytes")
		}
	}
	if len(c.Categories) < 1 || len(c.Categories) > 40 {
		return bad("categories", "want 1–40 categories")
	}
	c.categoryMap = map[string]bool{}
	for _, cat := range c.Categories {
		if !nameRe.MatchString(cat.Name) || len(cat.Name) > 32 {
			return bad("categories", "%q is not a kebab-case name of at most 32 bytes", cat.Name)
		}
		if c.categoryMap[cat.Name] {
			return bad("categories", "%q is listed twice", cat.Name)
		}
		if d := strings.TrimSpace(cat.Description); d == "" || len(d) > 300 {
			return bad("categories", "%q needs a description of 1–300 bytes", cat.Name)
		}
		c.categoryMap[cat.Name] = true
	}
	if len(c.LensesList) > 100 {
		return bad("lenses", "at most 100 lenses")
	}
	for _, l := range c.LensesList {
		if strings.TrimSpace(l) == "" || len(l) > 400 {
			return bad("lenses", "want lenses of 1–400 bytes")
		}
	}
	return nil
}

// CategoryNames lists the configured categories in order.
func (c *Config) CategoryNames() []string {
	out := make([]string, 0, len(c.Categories))
	for _, cat := range c.Categories {
		out = append(out, cat.Name)
	}
	return out
}
