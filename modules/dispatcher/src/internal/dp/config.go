package dp

import (
	"encoding/json"
	"fmt"
	"path"
	"regexp"
	"slices"
	"sort"
	"strings"
)

var (
	nameRe  = regexp.MustCompile(`^[a-z][a-z0-9]*(-[a-z0-9]+)*$`)
	entryRe = regexp.MustCompile(`^[a-z0-9][a-z0-9.-]{0,63}$`)
	valueRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:/@+-]{0,127}$`)
	actorRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:@-]{0,63}$`)
)

// Tools ranks what an agent may touch: none < read < full.
var Tools = map[string]int{"none": 0, "read": 1, "full": 2}

// Wheres are where a prompt goes: this machine, a paid service, a free one that may train on it.
var Wheres = []string{"local", "cloud", "free"}

// JudgmentRoles are the roles an untrusted agent never gets: they need judgment.
var JudgmentRoles = []string{"review", "plan", "code"}

// WeightKeys are the parts of a candidate's score.
var WeightKeys = []string{"fit", "over_tier", "under_tier", "good_at", "cost", "headroom", "load", "spread", "success", "prefer", "curated"}

// Hint is what a proposal's agent hint asks for: a role and the tools the work needs.
type Hint struct {
	Role  string `json:"role"`
	Needs string `json:"needs"`
}

// Entry is one way to run an agent: the router's catalog, or an automatic one.
type Entry struct {
	ID      string            `json:"id"`
	Agent   string            `json:"agent"`
	Params  map[string]string `json:"params,omitempty"`
	Tier    int               `json:"tier"`
	Cost    int               `json:"cost"`
	Speed   int               `json:"speed"`
	Tools   string            `json:"tools"`
	Where   string            `json:"where"`
	GoodAt  []string          `json:"good_at"`
	Enabled *bool             `json:"enabled,omitempty"`
	Note    string            `json:"note,omitempty"`
	Source  string            `json:"-"`
}

// On reports whether the entry is turned on (absent = on).
func (e Entry) On() bool { return e.Enabled == nil || *e.Enabled }

// When is the part of a need a rule applies to; an empty field matches anything.
type When struct {
	Role          []string `json:"role,omitempty"`
	Needs         []string `json:"needs,omitempty"`
	ComplexityMin int      `json:"complexity_min,omitempty"`
	ComplexityMax int      `json:"complexity_max,omitempty"`
	Share         *bool    `json:"share,omitempty"`
	LocalOnly     *bool    `json:"local_only,omitempty"`
}

// Rule bounds or steers the choice for the needs it matches.
type Rule struct {
	ID        string   `json:"id"`
	When      When     `json:"when"`
	MinTier   int      `json:"min_tier,omitempty"`
	MaxTier   int      `json:"max_tier,omitempty"`
	Prefer    []string `json:"prefer,omitempty"`
	Avoid     []string `json:"avoid,omitempty"`
	OnlyWhere []string `json:"only_where,omitempty"`
	Note      string   `json:"note,omitempty"`
}

// Config mirrors config.default.toml.
type Config struct {
	Enabled   bool   `json:"enabled"`
	Auto      string `json:"auto"`
	Share     bool   `json:"share"`
	LocalOnly bool   `json:"local_only"`
	Need      struct {
		DefaultHint string `json:"default_hint"`
		NoWorkdir   string `json:"no_workdir"`
	} `json:"need"`
	Hints          map[string]Hint    `json:"hints"`
	CategoryHints  map[string]string  `json:"category_hints"`
	SizeComplexity map[string]int     `json:"size_complexity"`
	Roles          map[string]int     `json:"roles"`
	Complexity     []int              `json:"complexity"`
	Exclude        []string           `json:"exclude"`
	Untrusted      []string           `json:"untrusted"`
	Tiers          map[string]int     `json:"tiers"`
	Weights        map[string]float64 `json:"weights"`
	Retry          struct {
		PostponeMinutes int `json:"postpone_minutes"`
		MaxPostpones    int `json:"max_postpones"`
		MaxAttempts     int `json:"max_attempts"`
	} `json:"retry"`
	Modules struct {
		Fleet  string `json:"fleet"`
		Worker string `json:"worker"`
	} `json:"modules"`
	Gates struct {
		HumanActors []string `json:"human_actors"`
		TickActors  []string `json:"tick_actors"`
		DirActors   []string `json:"dir_actors"`
	} `json:"gates"`
	Keep struct {
		Dispatches int `json:"dispatches"`
	} `json:"keep"`
	Catalog []Entry `json:"catalog"`
	Rules   []Rule  `json:"rules"`
}

func off() *bool { f := false; return &f }

func entry(id, agent, model, effort string, tier, cost, speed int, tools string, goodAt []string, note string) Entry {
	e := Entry{ID: id, Agent: agent, Tier: tier, Cost: cost, Speed: speed, Tools: tools, Where: "cloud", GoodAt: goodAt, Note: note}
	if model != "" || effort != "" {
		e.Params = map[string]string{}
		if model != "" {
			e.Params["model"] = model
		}
		if effort != "" {
			e.Params["effort"] = effort
		}
	}
	return e
}

// Defaults returns the values of config.default.toml.
func Defaults() Config {
	var c Config
	c.Auto = "auto"
	c.Need.DefaultHint, c.Need.NoWorkdir = "write", "hold"
	c.Hints = map[string]Hint{
		"code": {"code", "full"}, "ops": {"code", "full"}, "research": {"research", "read"},
		"write": {"write", "none"}, "art": {"write", "none"},
	}
	c.CategoryHints = map[string]string{
		"upkeep": "code", "improve": "code", "build": "code", "automate": "code",
		"research": "research", "learn": "research", "security": "research",
		"art": "art", "concept": "write", "wild": "write",
	}
	c.SizeComplexity = map[string]int{"S": 2, "M": 3, "L": 4, "XL": 5}
	c.Roles = map[string]int{"classify": 1, "extract": 1, "summarize": 2, "translate": 2, "chat": 2,
		"write": 3, "research": 3, "review": 4, "plan": 4, "code": 4}
	c.Complexity = []int{-1, 0, 0, 1, 2}
	c.Exclude = []string{"echo", "echo-*"}
	c.Untrusted = []string{"*abliterated*", "*uncensored*", "*dolphin*", "*smollm*", "*-0.6b*", "*-135m*", "*0.8b*", "*-shell"}
	c.Tiers = map[string]int{}
	c.Weights = map[string]float64{"fit": 3, "over_tier": 1, "under_tier": 4, "good_at": 1.5, "cost": 0.3,
		"headroom": 2, "load": 1.5, "spread": 0.4, "success": 2, "prefer": 2, "curated": 1}
	c.Retry.PostponeMinutes, c.Retry.MaxPostpones, c.Retry.MaxAttempts = 30, 16, 2
	c.Modules.Fleet, c.Modules.Worker = "fleet", "worker"
	c.Gates.HumanActors = []string{"cli", "web", "tui"}
	c.Gates.TickActors = []string{"core:schedule"}
	c.Gates.DirActors = []string{}
	c.Keep.Dispatches = 1000
	small := []string{"classify", "extract", "summarize", "translate", "chat"}
	c.Catalog = []Entry{
		entry("claude-haiku-low", "claude", "haiku", "low", 2, 1, 3, "none", small, "Haiku at low effort: labels, fields, short summaries."),
		entry("gemini-cli-flash", "gemini", "gemini-2.5-flash", "", 2, 1, 3, "read", []string{"summarize", "research", "extract"}, "Gemini CLI in plan mode: can read files, cheap."),
		entry("claude-sonnet-medium", "claude", "sonnet", "medium", 3, 3, 2, "none", []string{"write", "research", "review", "plan", "code"}, "Sonnet at medium effort, no tools."),
		entry("codex-medium", "codex", "", "medium", 3, 3, 2, "read", []string{"code", "review", "research"}, "Codex, read-only sandbox: reads the project, changes nothing."),
		entry("gemini-cli-pro", "gemini", "gemini-2.5-pro", "", 3, 2, 2, "read", []string{"research", "summarize", "write"}, "Gemini Pro in plan mode: long context, reads files."),
		entry("claude-sonnet-high", "claude", "sonnet", "high", 4, 4, 2, "none", []string{"write", "review", "plan", "code"}, "Sonnet at its default effort (high)."),
		entry("codex-high", "codex", "", "high", 4, 4, 1, "read", []string{"code", "review"}, "Codex, high reasoning effort, read-only."),
		entry("claude-opus-medium", "claude", "opus", "medium", 4, 6, 2, "none", []string{"plan", "review", "code", "write"}, "Opus at its default effort (medium)."),
		entry("claude-full-sonnet-high", "claude-full", "sonnet", "high", 4, 4, 2, "full", []string{"code"}, "Full access: changes files and runs commands. Every job waits for a stamp."),
		entry("codex-full-high", "codex-full", "", "high", 4, 4, 1, "full", []string{"code"}, "Full access, no sandbox. Every job waits for a stamp."),
		entry("claude-opus-xhigh", "claude", "opus", "xhigh", 5, 8, 1, "none", []string{"plan", "review", "code"}, "Opus at xhigh: hard planning, hard reviews."),
		entry("codex-xhigh", "codex", "", "xhigh", 5, 6, 1, "read", []string{"code", "review"}, "Codex at xhigh, read-only."),
		entry("claude-full-opus-xhigh", "claude-full", "opus", "xhigh", 5, 8, 1, "full", []string{"code"}, "Opus at xhigh with full access: the hardest code changes. Waits for a stamp."),
		entry("codex-full-xhigh", "codex-full", "", "xhigh", 5, 6, 1, "full", []string{"code"}, "Codex at xhigh with full access. Waits for a stamp."),
		entry("claude-fable", "claude", "claude-fable-5-2", "high", 5, 10, 1, "none", []string{"plan", "review", "code", "research"}, "Fable: the most capable model, costlier than Opus. Turn on (enabled = true) for tier-5 planning and reviews."),
		entry("claude-full-fable", "claude-full", "claude-fable-5-2", "high", 5, 10, 1, "full", []string{"code"}, "Fable with full access. Off by default, like claude-fable."),
	}
	c.Catalog[14].Enabled, c.Catalog[15].Enabled = off(), off()
	c.Rules = []Rule{
		{ID: "sorting-stays-cheap", When: When{Role: []string{"classify", "extract"}, ComplexityMax: 4}, MaxTier: 2,
			Note: "Sorting and pulling out fields never needs more than a small model."},
		{ID: "code-with-tools", When: When{Role: []string{"code"}, Needs: []string{"full"}}, MinTier: 4, Prefer: []string{"claude-full-sonnet-high"},
			Note: "Changing a project is never left to a weak model."},
		{ID: "hardest-thinking", When: When{Role: []string{"plan", "review"}, ComplexityMin: 5}, Prefer: []string{"claude-fable", "claude-opus-xhigh"},
			Note: "The hardest plans and reviews: Fable when it is turned on, otherwise Opus at xhigh."},
		{ID: "judgment-not-free", When: When{Role: []string{"review", "plan", "code"}}, OnlyWhere: []string{"local", "cloud"},
			Note: "Reviews, plans and code are not sent to free services, even with share."},
	}
	return c
}

// LoadConfig merges KOMBINAT_CONFIG (the core's merged JSON) over the
// defaults and checks every value. Arrays (catalog, rules, lists) replace the
// defaults whole; tables (hints, roles, weights, tiers) merge key by key.
func LoadConfig(raw string) (Config, error) {
	c := Defaults()
	if strings.TrimSpace(raw) != "" {
		if err := json.Unmarshal([]byte(raw), &c); err != nil {
			return c, fail(exitConfig, "KOMBINAT_CONFIG: %v", err)
		}
	}
	return c, c.check()
}

func validGlob(p string) bool {
	_, err := path.Match(p, "x")
	return p != "" && err == nil
}

func (c *Config) check() error {
	bad := func(key, format string, a ...any) error {
		return fail(exitConfig, "config %s: %s", key, fmt.Sprintf(format, a...))
	}
	if !nameRe.MatchString(c.Auto) {
		return bad("auto", "%q is not a kebab-case word", c.Auto)
	}
	if c.Need.NoWorkdir != "hold" && c.Need.NoWorkdir != "plan" {
		return bad("need.no_workdir", "%q is not hold or plan", c.Need.NoWorkdir)
	}
	for _, r := range sortedKeys(c.Roles) {
		if !nameRe.MatchString(r) || c.Roles[r] < 1 || c.Roles[r] > 5 {
			return bad("roles."+r, "a role is a kebab-case name with a tier 1–5")
		}
	}
	for _, need := range []string{"plan"} {
		if _, ok := c.Roles[need]; !ok && c.Need.NoWorkdir == "plan" {
			return bad("roles", "need.no_workdir = \"plan\" needs the role %s", need)
		}
	}
	for _, h := range sortedKeys(c.Hints) {
		v := c.Hints[h]
		if _, ok := c.Roles[v.Role]; !ok || !nameRe.MatchString(h) || h == "human" {
			return bad("hints."+h, "role %q is not in roles (and human is never a hint here)", v.Role)
		}
		if _, ok := Tools[v.Needs]; !ok {
			return bad("hints."+h+".needs", "%q is not none, read or full", v.Needs)
		}
	}
	if _, ok := c.Hints[c.Need.DefaultHint]; !ok {
		return bad("need.default_hint", "%q is not in hints", c.Need.DefaultHint)
	}
	for _, k := range sortedKeys(c.CategoryHints) {
		if _, ok := c.Hints[c.CategoryHints[k]]; !ok && c.CategoryHints[k] != "human" {
			return bad("category_hints."+k, "%q is not in hints", c.CategoryHints[k])
		}
	}
	for _, k := range sortedKeys(c.SizeComplexity) {
		if v := c.SizeComplexity[k]; v < 1 || v > 5 {
			return bad("size_complexity."+k, "%d is outside 1–5", v)
		}
	}
	if len(c.Complexity) != 5 {
		return bad("complexity", "needs 5 offsets, one per complexity 1–5")
	}
	for i, v := range c.Complexity {
		if v < -4 || v > 4 {
			return bad("complexity", "offset %d of complexity %d is outside -4–4", v, i+1)
		}
	}
	for k, list := range map[string][]string{"exclude": c.Exclude, "untrusted": c.Untrusted} {
		for _, g := range list {
			if !validGlob(g) {
				return bad(k, "%q is not a name pattern", g)
			}
		}
	}
	for _, a := range sortedKeys(c.Tiers) {
		if !nameRe.MatchString(a) || c.Tiers[a] < 1 || c.Tiers[a] > 5 {
			return bad("tiers."+a, "an agent name with a tier 1–5")
		}
	}
	for _, k := range sortedKeys(c.Weights) {
		if !slices.Contains(WeightKeys, k) {
			return bad("weights."+k, "not one of %s", strings.Join(WeightKeys, ", "))
		}
		if v := c.Weights[k]; v < 0 || v > 100 {
			return bad("weights."+k, "%g is outside 0–100", v)
		}
	}
	for _, r := range []struct {
		k         string
		v, lo, hi int
	}{
		{"retry.postpone_minutes", c.Retry.PostponeMinutes, 1, 1440}, {"retry.max_postpones", c.Retry.MaxPostpones, 0, 1000},
		{"retry.max_attempts", c.Retry.MaxAttempts, 1, 10}, {"keep.dispatches", c.Keep.Dispatches, 10, 100000},
	} {
		if r.v < r.lo || r.v > r.hi {
			return bad(r.k, "%d is outside %d–%d", r.v, r.lo, r.hi)
		}
	}
	for k, v := range map[string]string{"modules.fleet": c.Modules.Fleet, "modules.worker": c.Modules.Worker} {
		if !nameRe.MatchString(v) || v == "dispatcher" {
			return bad(k, "%q is not another module's name", v)
		}
	}
	for k, list := range map[string][]string{"gates.human_actors": c.Gates.HumanActors, "gates.tick_actors": c.Gates.TickActors, "gates.dir_actors": c.Gates.DirActors} {
		for _, a := range list {
			if !actorRe.MatchString(a) {
				return bad(k, "%q is not an actor name", a)
			}
		}
	}
	seen := map[string]bool{}
	for i, e := range c.Catalog {
		k := fmt.Sprintf("catalog[%d]", i)
		switch {
		case !entryRe.MatchString(e.ID) || seen[e.ID] || strings.HasPrefix(e.ID, "auto-"):
			return bad(k+".id", "%q is not a unique id (lowercase, digits, dots, dashes; auto- is the dispatcher's)", e.ID)
		case !nameRe.MatchString(e.Agent):
			return bad(k+".agent", "%q is not an agent name", e.Agent)
		case e.Tier < 1 || e.Tier > 5:
			return bad(k+".tier", "%d is outside 1–5", e.Tier)
		case e.Cost < 0 || e.Cost > 100 || e.Speed < 0 || e.Speed > 5:
			return bad(k, "cost is 0–100 and speed 0–5")
		case !slices.Contains(Wheres, e.Where):
			return bad(k+".where", "%q is not local, cloud or free", e.Where)
		}
		if _, ok := Tools[e.Tools]; !ok {
			return bad(k+".tools", "%q is not none, read or full", e.Tools)
		}
		for p, v := range e.Params {
			if (p != "model" && p != "effort") || !valueRe.MatchString(v) {
				return bad(k+".params", "only model and effort, plain values (%s = %q)", p, v)
			}
		}
		for _, g := range e.GoodAt {
			if _, ok := c.Roles[g]; !ok {
				return bad(k+".good_at", "%q is not in roles", g)
			}
		}
		seen[e.ID] = true
	}
	seen = map[string]bool{}
	for i, r := range c.Rules {
		k := fmt.Sprintf("rules[%d]", i)
		if !entryRe.MatchString(r.ID) || seen[r.ID] {
			return bad(k+".id", "%q is not a unique id", r.ID)
		}
		seen[r.ID] = true
		if r.MinTier < 0 || r.MinTier > 5 || r.MaxTier < 0 || r.MaxTier > 5 || (r.MaxTier > 0 && r.MinTier > r.MaxTier) {
			return bad(k, "min_tier and max_tier are 1–5 (0 = none), min not above max")
		}
		if r.When.ComplexityMin < 0 || r.When.ComplexityMin > 5 || r.When.ComplexityMax < 0 || r.When.ComplexityMax > 5 {
			return bad(k+".when", "complexity bounds are 1–5 (0 = none)")
		}
		for _, role := range r.When.Role {
			if _, ok := c.Roles[role]; !ok {
				return bad(k+".when.role", "%q is not in roles", role)
			}
		}
		for _, n := range r.When.Needs {
			if _, ok := Tools[n]; !ok {
				return bad(k+".when.needs", "%q is not none, read or full", n)
			}
		}
		for _, w := range r.OnlyWhere {
			if !slices.Contains(Wheres, w) {
				return bad(k+".only_where", "%q is not local, cloud or free", w)
			}
		}
	}
	return nil
}

func sortedKeys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// weight reads one weight (absent = 0).
func (c Config) weight(k string) float64 { return c.Weights[k] }
