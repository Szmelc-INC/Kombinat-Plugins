package dp

import (
	"fmt"
	"math"
	"path"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
)

// ---- what the work needs ------------------------------------------------------------

// Need is the role, complexity (1–5) and tools of one piece of work. Hold says
// why it cannot go to an agent as it is ("" = it can).
type Need struct {
	Hint       string `json:"hint,omitempty"`
	Role       string `json:"role"`
	Complexity int    `json:"complexity"`
	Needs      string `json:"needs"`
	Downgraded bool   `json:"downgraded,omitempty"`
	Hold       string `json:"hold,omitempty"`
}

// NeedIn is what a caller says about the work: a hint, a category and a size
// (a proposal's), or a role, complexity and tools given directly; Dir says the
// caller gave a working directory (enqueue --dir).
type NeedIn struct {
	Hint, Category, Size string
	Role                 string
	Complexity           int
	Needs                string
	Dir                  bool
}

// NeedFor turns what the caller said into a need. Work that changes files runs
// only in a working directory the caller gave (enqueue --dir, checked again by
// the worker); without one it is held, or downgraded to a read-only plan when
// need.no_workdir says so. A directory goes only with such work: the worker
// gives one only to a full-access agent.
func (c Config) NeedFor(in NeedIn) (Need, error) {
	cx := 3
	if in.Size != "" {
		v, ok := c.SizeComplexity[in.Size]
		if !ok {
			return Need{}, fail(exitUsage, "--size %q is not one of %s", in.Size, strings.Join(sortedKeys(c.SizeComplexity), ", "))
		}
		cx = v
	}
	if in.Complexity != 0 {
		if in.Complexity < 1 || in.Complexity > 5 {
			return Need{}, fail(exitUsage, "--complexity must be 1–5")
		}
		cx = in.Complexity
	}
	var n Need
	if in.Role != "" {
		if in.Hint != "" || in.Category != "" {
			return Need{}, fail(exitUsage, "--role replaces --hint and --category; give one or the other")
		}
		if _, ok := c.Roles[in.Role]; !ok {
			return Need{}, fail(exitUsage, "--role %q is not one of %s", in.Role, strings.Join(sortedKeys(c.Roles), ", "))
		}
		needs := in.Needs
		if needs == "" {
			needs = "none"
		}
		if _, ok := Tools[needs]; !ok {
			return Need{}, fail(exitUsage, "--needs %q is not none, read or full", needs)
		}
		n = Need{Role: in.Role, Complexity: cx, Needs: needs}
	} else {
		if in.Needs != "" {
			return Need{}, fail(exitUsage, "--needs goes with --role")
		}
		hint := in.Hint
		if hint == "" && in.Category != "" {
			hint = c.CategoryHints[in.Category]
		}
		if hint == "" {
			hint = c.Need.DefaultHint
		}
		if hint == "human" {
			return Need{Hint: "human", Hold: "the work is for the human (agent hint human)"}, nil
		}
		h, ok := c.Hints[hint]
		if !ok {
			return Need{}, fail(exitUsage, "--hint %q is not one of %s", hint, strings.Join(append(sortedKeys(c.Hints), "human"), ", "))
		}
		n = Need{Hint: hint, Role: h.Role, Complexity: cx, Needs: h.Needs}
	}
	if in.Dir && n.Needs != "full" {
		return Need{}, fail(exitUsage, "--dir goes with work that changes files (needs full); this work needs %s", n.Needs)
	}
	if n.Needs == "full" && !in.Dir {
		if c.Need.NoWorkdir == "plan" {
			n.Role, n.Needs, n.Downgraded = "plan", "read", true
		} else {
			n.Hold = "the work changes files: give it a working directory the human chose (--dir)"
		}
	}
	return n, nil
}

// ---- what the fleet says --------------------------------------------------------------

// FleetAgent is one agent of `fleet --json agents --all`.
type FleetAgent struct {
	Name    string   `json:"name"`
	Kind    string   `json:"kind"`
	Model   string   `json:"model"`
	Effort  string   `json:"effort"`
	Access  string   `json:"access"`
	Pool    string   `json:"pool"`
	Adapter string   `json:"adapter"`
	Models  []string `json:"models"`
	Efforts []string `json:"efforts"`
	Found   bool     `json:"found"`
	Missing string   `json:"missing"`
	Desc    string   `json:"description"`
}

// FleetPool is one pool of `fleet --json meter`.
type FleetPool struct {
	Pool     string   `json:"pool"`
	Agents   []string `json:"agents"`
	State    string   `json:"state"`
	Why      string   `json:"why"`
	Day      int      `json:"day"`
	Headroom *float64 `json:"headroom"`
}

// FleetBusy is one agent of `fleet --json now`.
type FleetBusy struct {
	Agent        string  `json:"agent"`
	Running      []int64 `json:"running"`
	Queued       int     `json:"queued"`
	WaitingStamp int     `json:"waiting_stamp"`
}

// FleetStat is one agent of `fleet --json stats`.
type FleetStat struct {
	Agent     string   `json:"agent"`
	Done      int      `json:"done"`
	Failed    int      `json:"failed"`
	Success   *float64 `json:"success"`
	LastProbe string   `json:"last_probe"`
}

// Snapshot is the fleet at one moment: who exists, each pool's allowance,
// who is busy and how each agent did.
type Snapshot struct {
	Agents []FleetAgent
	Pools  []FleetPool
	Busy   []FleetBusy
	Stats  []FleetStat
	Notes  []string
}

func (s Snapshot) poolOf(a FleetAgent) *FleetPool {
	for i := range s.Pools {
		if slices.Contains(s.Pools[i].Agents, a.Name) {
			return &s.Pools[i]
		}
	}
	name := a.Pool
	if name == "" {
		name = a.Adapter
	}
	for i := range s.Pools {
		if s.Pools[i].Pool == name {
			return &s.Pools[i]
		}
	}
	return &FleetPool{Pool: name, State: "ok"}
}

// ---- who can do it ----------------------------------------------------------------------

var sizeRe = regexp.MustCompile(`(?i)(?:^|[^a-z0-9.])e?(\d+(?:\.\d+)?)b(?:[^a-z]|$)`)
var gbRe = regexp.MustCompile(`\((\d+(?:\.\d+)?) GB\)`)

func matchAny(globs []string, name string) bool {
	for _, g := range globs {
		if ok, _ := path.Match(g, name); ok {
			return true
		}
	}
	return false
}

// autoEntry is an entry for an agent the catalog does not know, guessed from its kind.
func (c Config) autoEntry(a FleetAgent) Entry {
	e := Entry{ID: "auto-" + a.Name, Agent: a.Name, Source: "auto"}
	switch a.Kind {
	case "local":
		b := 4.0
		if m := sizeRe.FindStringSubmatch(a.Model); m != nil {
			b, _ = strconv.ParseFloat(m[1], 64)
		} else if m := gbRe.FindStringSubmatch(a.Desc); m != nil {
			g, _ := strconv.ParseFloat(m[1], 64)
			b = g * 1.6
		}
		e.Tier, e.Speed = 1, 3
		if b >= 25 {
			e.Tier, e.Speed = 3, 1
		} else if b >= 7 {
			e.Tier, e.Speed = 2, 2
		}
		e.Tools, e.Where = "none", "local"
		e.GoodAt = []string{"chat", "summarize", "translate", "write"}
		if e.Tier == 1 {
			e.GoodAt = []string{"classify", "extract", "chat"}
		}
		e.Note = fmt.Sprintf("auto: a local model, about %gB", b)
	case "api":
		free := strings.HasSuffix(a.Model, ":free")
		e.Tier, e.Cost, e.Speed, e.Tools, e.Where = 2, 1, 3, "none", "cloud"
		if free {
			e.Cost, e.Where = 0, "free"
		}
		e.GoodAt = []string{"chat", "summarize", "write", "translate"}
		e.Note = "auto: a model behind an API"
	default: // harness, test
		if a.Access == "full" {
			e.Tier, e.Cost, e.Speed, e.Tools, e.Where = 4, 4, 1, "full", "cloud"
			e.GoodAt = []string{"code"}
			e.Note = "auto: a harness with full access"
		} else {
			e.Tier, e.Cost, e.Speed, e.Tools, e.Where = 3, 3, 2, "read", "cloud"
			e.GoodAt = []string{"research", "review", "code", "write", "summarize"}
			e.Note = "auto: a harness that reads"
		}
	}
	if t, ok := c.Tiers[a.Name]; ok {
		e.Tier = t
		e.Note += fmt.Sprintf(", tier %d set in config tiers", t)
	} else if matchAny(c.Untrusted, a.Name) {
		e.Tier, e.GoodAt = 1, []string{"chat"}
		e.Note += ", untrusted until given a tier in config tiers"
	}
	return e
}

// entries are the catalog entries of agents the fleet knows, then an automatic one for every agent
// no usable catalog entry covers.
func (c Config) entries(snap Snapshot) ([]Entry, map[string]FleetAgent) {
	agents := map[string]FleetAgent{}
	for _, a := range snap.Agents {
		agents[a.Name] = a
	}
	var out []Entry
	covered := map[string]bool{}
	for _, e := range c.Catalog {
		if a, ok := agents[e.Agent]; ok {
			e.Source = "catalog"
			out = append(out, e)
			// Only an entry the agent can take covers it: an agent whose entries all need
			// params its fleet lists lack still gets an automatic entry without params.
			if e.On() && paramsProblem(a, e.Params) == "" {
				covered[e.Agent] = true
			}
		}
	}
	for _, a := range snap.Agents {
		if !covered[a.Name] {
			out = append(out, c.autoEntry(a))
		}
	}
	return out, agents
}

// paramsProblem checks job params against what the fleet lets the agent take.
func paramsProblem(a FleetAgent, params map[string]string) string {
	for _, k := range []string{"model", "effort"} {
		v, ok := params[k]
		if !ok || v == "" {
			continue
		}
		own, list := a.Model, a.Models
		if k == "effort" {
			own, list = a.Effort, a.Efforts
		}
		if v != own && !slices.Contains(list, v) {
			return fmt.Sprintf("params: %s %s is not in the agent's %ss (fleet)", k, v, k)
		}
	}
	return ""
}

// PickOpts are the limits of one pick: an agent the human chose, agents that
// already failed this work, the attempt (0 = first) and the caller's params.
type PickOpts struct {
	Forced  string
	Exclude []string
	Attempt int
	Params  map[string]string
}

// Candidate is one entry with its score parts, or why it cannot take the work.
type Candidate struct {
	Entry  string             `json:"entry"`
	Agent  string             `json:"agent"`
	Pool   string             `json:"pool"`
	Tier   int                `json:"tier"`
	Source string             `json:"source"`
	Where  string             `json:"where"`
	Tools  string             `json:"tools"`
	OK     bool               `json:"ok"`
	Why    string             `json:"why,omitempty"`
	Score  float64            `json:"score,omitempty"`
	Parts  map[string]float64 `json:"parts,omitempty"`
	Params map[string]string  `json:"params,omitempty"`
	cost   int
	under  bool
}

// Pick is the chosen agent and why.
type Pick struct {
	Agent      string             `json:"agent"`
	Entry      string             `json:"entry"`
	Pool       string             `json:"pool"`
	Params     map[string]string  `json:"params"`
	Tier       int                `json:"tier"`
	Required   int                `json:"required_tier"`
	Score      float64            `json:"score"`
	Parts      map[string]float64 `json:"parts"`
	Reason     string             `json:"reason"`
	Candidates []Candidate        `json:"candidates"`
}

// NobodyError says that no agent can take the work now, with every candidate's reason.
type NobodyError struct {
	Msg        string
	Candidates []Candidate
}

func (e *NobodyError) Error() string { return e.Msg }

func (c Config) ruleMatches(r Rule, n Need) bool {
	w := r.When
	return (len(w.Role) == 0 || slices.Contains(w.Role, n.Role)) &&
		(len(w.Needs) == 0 || slices.Contains(w.Needs, n.Needs)) &&
		(w.ComplexityMin == 0 || n.Complexity >= w.ComplexityMin) &&
		(w.ComplexityMax == 0 || n.Complexity <= w.ComplexityMax) &&
		(w.Share == nil || *w.Share == c.Share) &&
		(w.LocalOnly == nil || *w.LocalOnly == c.LocalOnly)
}

func round2(v float64) float64 { return math.Round(v*100) / 100 }

// Choose picks the agent for one need: every entry is refused for a reason or
// scored part by part, the strongest-enough one with the best score wins.
func (c Config) Choose(snap Snapshot, n Need, o PickOpts) (Pick, error) {
	if n.Hold != "" {
		return Pick{}, fail(exitConflict, "%s", n.Hold)
	}
	cx := max(1, min(5, n.Complexity))
	required := c.Roles[n.Role] + c.Complexity[cx-1] + o.Attempt
	var rules []Rule
	lo, hi := 1, 5
	var prefer []string
	for _, r := range c.Rules {
		if !c.ruleMatches(r, n) {
			continue
		}
		rules = append(rules, r)
		if r.MinTier > 0 {
			lo = max(lo, r.MinTier)
		}
		if r.MaxTier > 0 {
			hi = min(hi, r.MaxTier)
		}
		for _, p := range r.Prefer {
			if !slices.Contains(prefer, p) {
				prefer = append(prefer, p)
			}
		}
	}
	required = max(lo, min(hi, max(1, min(5, required))))
	if o.Forced != "" {
		lo, hi = 1, 5
	}
	entries, agents := c.entries(snap)
	busy := map[string]int{}
	for _, b := range snap.Busy {
		if a, ok := agents[b.Agent]; ok {
			busy[snap.poolOf(a).Pool] += len(b.Running) + b.Queued + b.WaitingStamp
		}
	}
	stats := map[string]FleetStat{}
	for _, s := range snap.Stats {
		stats[s.Agent] = s
	}
	w := c.weight
	var cands []Candidate
	for _, e := range entries {
		a := agents[e.Agent]
		pool := snap.poolOf(a)
		params := map[string]string{}
		for k, v := range e.Params {
			params[k] = v
		}
		for k, v := range o.Params {
			if v != "" {
				params[k] = v
			}
		}
		cd := Candidate{Entry: e.ID, Agent: e.Agent, Pool: pool.Pool, Tier: e.Tier, Source: e.Source, Where: e.Where, Tools: e.Tools, Params: params, cost: e.Cost}
		why := ""
		switch {
		case o.Forced != "" && e.Agent != o.Forced:
			why = "the caller chose " + o.Forced
		case !e.On():
			why = "turned off in the catalog (enabled = false)"
		case !a.Found:
			why = a.Missing
			if why == "" {
				why = "the fleet cannot run it here"
			}
		case a.Kind == "test" && o.Forced == "":
			why = "a test agent"
		case matchAny(c.Exclude, a.Name) && o.Forced == "":
			why = "excluded in config (exclude)"
		case slices.Contains(o.Exclude, e.Agent) || slices.Contains(o.Exclude, e.ID):
			why = "already failed this work"
		default:
			why = paramsProblem(a, params)
		}
		if why == "" {
			why = c.refusal(e, a, n, rules, lo, hi)
		}
		if why == "" {
			switch {
			case e.Source == "auto" && matchAny(c.Untrusted, a.Name) && slices.Contains(JudgmentRoles, n.Role) && c.Tiers[a.Name] == 0:
				why = fmt.Sprintf("untrusted for %s (give it a tier in config tiers)", n.Role)
			case pool.State == "out":
				why = fmt.Sprintf("pool %s: %s", pool.Pool, pool.Why)
			}
		}
		cd.Why, cd.OK = why, why == ""
		if cd.OK {
			parts := map[string]float64{}
			d := e.Tier - required
			switch {
			case d == 0:
				parts["fit"] = w("fit")
			case d > 0:
				parts["fit"] = w("fit") - w("over_tier")*float64(d)
			default:
				parts["fit"] = -w("under_tier") * float64(-d)
			}
			if slices.Contains(e.GoodAt, n.Role) {
				parts["good_at"] = w("good_at")
			}
			parts["cost"] = -w("cost") * float64(e.Cost)
			head := 1.0
			if pool.Headroom != nil {
				head = *pool.Headroom
			}
			parts["headroom"] = w("headroom") * head
			parts["load"] = -w("load") * float64(busy[pool.Pool])
			parts["spread"] = -w("spread") * float64(pool.Day)
			if s, ok := stats[e.Agent]; ok {
				if s.Done+s.Failed >= 3 && s.Success != nil {
					parts["success"] = w("success") * (*s.Success - 0.75)
				}
				if s.LastProbe == "failed" {
					parts["success"] -= w("success")
				}
			}
			if slices.Contains(prefer, e.ID) || slices.Contains(prefer, e.Agent) {
				parts["prefer"] = w("prefer")
			}
			if e.Source == "catalog" {
				parts["curated"] = w("curated")
			}
			cd.Parts = map[string]float64{}
			for k, v := range parts {
				if v = round2(v); v != 0 {
					cd.Parts[k] = v
					cd.Score += v
				}
			}
			cd.Score = round2(cd.Score)
			cd.under = e.Tier < required
		}
		cands = append(cands, cd)
	}
	// Just enough, but enough: when somebody reaches the required tier, weaker agents don't get it.
	reach := false
	for _, cd := range cands {
		if cd.OK && !cd.under {
			reach = true
		}
	}
	ok := 0
	for i := range cands {
		if reach && cands[i].OK && cands[i].under {
			cands[i].OK, cands[i].Why, cands[i].Parts, cands[i].Score = false, fmt.Sprintf("tier %d is below the required %d", cands[i].Tier, required), nil, 0
		}
		if cands[i].OK {
			ok++
		}
	}
	head := fmt.Sprintf("role %s, complexity %d, needs %s", n.Role, cx, n.Needs)
	if o.Attempt > 0 {
		head += fmt.Sprintf(", attempt %d", o.Attempt+1)
	}
	head += fmt.Sprintf(" → tier %d", required)
	if len(rules) > 0 {
		ids := make([]string, len(rules))
		for i, r := range rules {
			ids[i] = r.ID
		}
		head += " (rules: " + strings.Join(ids, ", ") + ")"
	}
	// Ties: the cheaper, then the catalog's, then by name, so the same state always gives the same pick.
	sort.SliceStable(cands, func(i, j int) bool {
		a, b := cands[i], cands[j]
		if a.OK != b.OK {
			return a.OK
		}
		if a.Score != b.Score {
			return a.Score > b.Score
		}
		if a.cost != b.cost {
			return a.cost < b.cost
		}
		if (a.Source == "catalog") != (b.Source == "catalog") {
			return a.Source == "catalog"
		}
		return a.Entry < b.Entry
	})
	if ok == 0 {
		counts := map[string]int{}
		var order []string
		for _, cd := range cands {
			if counts[cd.Why] == 0 {
				order = append(order, cd.Why)
			}
			counts[cd.Why]++
		}
		sort.SliceStable(order, func(i, j int) bool { return counts[order[i]] > counts[order[j]] })
		var lines []string
		for _, why := range order[:min(8, len(order))] {
			if counts[why] > 1 {
				why = fmt.Sprintf("%s (×%d)", why, counts[why])
			}
			lines = append(lines, why)
		}
		msg := "no agent can take it now (" + head + ")"
		if len(lines) > 0 {
			msg += ": " + strings.Join(lines, "; ")
		} else {
			msg += ": the fleet lists no agent"
		}
		return Pick{Candidates: cands}, &NobodyError{Msg: msg, Candidates: cands}
	}
	win := cands[0]
	keys := sortedKeys(win.Parts)
	sort.SliceStable(keys, func(i, j int) bool { return win.Parts[keys[i]] > win.Parts[keys[j]] })
	var top []string
	for _, k := range keys[:min(3, len(keys))] {
		top = append(top, fmt.Sprintf("%s %+.1f", k, win.Parts[k]))
	}
	reason := fmt.Sprintf("%s; %s (pool %s, score %g: %s)", head, win.Entry, win.Pool, win.Score, strings.Join(top, ", "))
	if len(cands) > 1 && cands[1].OK {
		reason += fmt.Sprintf("; next %s (%g)", cands[1].Entry, cands[1].Score)
	}
	return Pick{Agent: win.Agent, Entry: win.Entry, Pool: win.Pool, Params: win.Params, Tier: win.Tier, Required: required,
		Score: win.Score, Parts: win.Parts, Reason: reason, Candidates: cands}, nil
}

// refusal says why an entry cannot do this work ("" = it can): the router's rules.
func (c Config) refusal(e Entry, a FleetAgent, n Need, rules []Rule, lo, hi int) string {
	if Tools[e.Tools] < Tools[n.Needs] {
		return fmt.Sprintf("tools %s, the work needs %s", e.Tools, n.Needs)
	}
	if n.Needs == "full" && a.Access != "full" {
		return "no full access"
	}
	// An agent that may change files and run commands only gets work that needs it.
	if n.Needs != "full" && a.Access == "full" {
		return "full access, the work does not need it"
	}
	if e.Where == "free" && !c.Share {
		return "a free external service: share is off"
	}
	if c.LocalOnly && (e.Where != "local" || (a.Kind != "local" && a.Kind != "test")) {
		return "not on this machine (local_only)"
	}
	for _, r := range rules {
		if slices.Contains(r.Avoid, e.ID) || slices.Contains(r.Avoid, e.Agent) {
			return "avoided by rule " + r.ID
		}
		if len(r.OnlyWhere) > 0 && !slices.Contains(r.OnlyWhere, e.Where) {
			return fmt.Sprintf("rule %s allows only %s", r.ID, strings.Join(r.OnlyWhere, ", "))
		}
	}
	if e.Tier < lo {
		return fmt.Sprintf("tier %d is below the rules' minimum %d", e.Tier, lo)
	}
	if e.Tier > hi {
		return fmt.Sprintf("tier %d is above the rules' maximum %d", e.Tier, hi)
	}
	return ""
}
