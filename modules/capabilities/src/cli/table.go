package main

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"
)

// agent is the part of a fleet agent this module reads.
type agent struct {
	Name          string   `json:"name"`
	Source        string   `json:"source"`
	Driver        string   `json:"driver"`
	Access        string   `json:"access"`
	Tier          string   `json:"tier"`
	ReadDirs      []string `json:"read_dirs"` // access look: the only folders it reads
	Web           *bool    `json:"web"`       // access look: nil = only without folders
	Model         string   `json:"model"`
	Effort        string   `json:"effort"`
	Models        []string `json:"models"`
	Efforts       []string `json:"efforts"`
	SharesPrompts *bool    `json:"shares_prompts"`
	Found         bool     `json:"found"`
	Missing       string   `json:"missing"`
}

// web reports whether an agent with the access look may use the web, by the fleet's rule.
func (a agent) web() bool {
	if a.Web != nil {
		return *a.Web
	}
	return len(a.ReadDirs) == 0
}

func (a agent) missing() string {
	if a.Missing == "" {
		return "the fleet does not say why"
	}
	return clean(a.Missing)
}

// probe is one probe of the fleet. A fleet before 0.5.0 only asks "does it answer" and names no check.
type probe struct {
	ID        int64     `json:"id"`
	Agent     string    `json:"agent"`
	Check     string    `json:"check"`
	Verdict   string    `json:"verdict"`
	CheckedAt time.Time `json:"checked_at"`
}

// proof is what the newest conclusive probe says about one capability.
type proof struct {
	Probe   int64     `json:"probe"`
	Verdict string    `json:"verdict"`
	Can     bool      `json:"can"`
	At      time.Time `json:"at"`
}

// Entry is one line of an agent's table.
type Entry struct {
	Capability string `json:"capability"`
	May        bool   `json:"may"`
	State      string `json:"state"`      // declared, verified, contradicted or unknown
	Registered *bool  `json:"registered"` // null: nobody said
	By         string `json:"by"`         // fleet, worker, config or ""
	Proof      *proof `json:"proof"`
	Why        string `json:"why"`
}

// sources is everything the other modules said in this run.
type sources struct {
	cfg       Config
	now       time.Time
	proofs    map[string]proof // agent + " " + capability
	probesErr error
	sets      []string
	setsErr   error
}

// Capabilities a probe of the fleet can speak about, by the probe's check.
var probed = map[string]string{"": "run", "answer": "run", "write": "files.write", "network": "network"}

// fixed are the capabilities every agent has a line for.
var fixed = []string{"run", "files.read", "files.write", "commands", "network", "conversation", "private"}

// conclusive reads a verdict: what it says, and whether it says anything.
// Any word this module does not know says nothing.
func conclusive(check, verdict string) (can, ok bool) {
	yes, no := []string{"yes"}, "no"
	if probed[check] == "run" {
		yes, no = []string{"ready", "answered"}, "failed"
	}
	can = slices.Contains(yes, verdict)
	return can, can || verdict == no
}

func (s *sources) readProbes(ctx context.Context) {
	var all []probe
	if s.probesErr = call(ctx, s.cfg.Modules.Fleet, &all, "probes", "--limit", "1000"); s.probesErr == nil {
		s.proofs = newest(all)
	}
}

func newest(all []probe) map[string]proof {
	out := map[string]proof{}
	for _, p := range all {
		capability, known := probed[p.Check]
		can, ok := conclusive(p.Check, p.Verdict)
		if !known || !ok {
			continue
		}
		key := p.Agent + " " + capability
		if old, seen := out[key]; !seen || p.ID > old.Probe {
			out[key] = proof{p.ID, p.Verdict, can, p.CheckedAt}
		}
	}
	return out
}

// readSets learns the names of the worker's tool sets, and nothing else of its config.
func (s *sources) readSets(ctx context.Context) {
	if s.cfg.Modules.Worker == "" {
		s.setsErr = fmt.Errorf("modules.worker is empty")
		return
	}
	var doc struct {
		Tools struct {
			Servers []struct {
				Set string `json:"set"`
			} `json:"servers"`
		} `json:"tools"`
	}
	if s.setsErr = call(ctx, s.cfg.Modules.Worker, &doc, "config"); s.setsErr != nil {
		return
	}
	for _, v := range doc.Tools.Servers {
		if v.Set != "" && !slices.Contains(s.sets, v.Set) {
			s.sets = append(s.sets, v.Set)
		}
	}
	slices.Sort(s.sets)
}

// declared is what the fleet and the worker say: yes, no or nothing (nil).
func (s *sources) declared(a agent, capability string) (says *bool, by, why string) {
	yes, no := true, false
	family, value, _ := strings.Cut(capability, ":")
	switch family {
	case "run":
		if !a.Found {
			return &no, "fleet", "it cannot run here: " + a.missing()
		}
		return &yes, "fleet", "the fleet can run it here"
	case "files.read", "files.write", "commands", "network":
		switch {
		case a.Access == "full" && a.Driver != "":
			return &yes, "fleet", "full access: its tools are on"
		case a.Access == "look" && a.Driver != "":
			switch {
			case family == "files.read" && len(a.ReadDirs) > 0:
				return &yes, "fleet", "it reads the folders the fleet lists for it, and no others"
			case family == "files.read":
				return &no, "fleet", "look access without folders: it reads the web only"
			case family == "network" && a.web():
				return &yes, "fleet", "look access: it searches and reads the web, nothing on this computer or its network"
			case family == "network":
				return &no, "fleet", "look access with folders: the web is off"
			}
			return &no, "fleet", "look access: it has reading tools only"
		case family == "files.write" && a.Driver != "" && a.Access == "read":
			return &no, "fleet", "read access: its tools are off or read-only"
		case a.Driver != "":
		case family == "files.write" && a.Tier == "read":
			return &no, "fleet", "its own command is registered at tier read"
		case family == "files.write" && (a.Tier == "write" || a.Tier == "exec"),
			family == "commands" && a.Tier == "exec":
			return &yes, "fleet", "its own command is registered at tier " + a.Tier
		}
	case "private":
		if a.SharesPrompts == nil {
			return nil, "", "the fleet does not say whether its prompts are shared"
		}
		if *a.SharesPrompts {
			return &no, "fleet", "its prompts go to a third party that may keep them"
		}
		return &yes, "fleet", "the fleet lists it with shares_prompts: false"
	case "model", "effort":
		have, own := a.Models, a.Model
		if family == "effort" {
			have, own = a.Efforts, a.Effort
		}
		if value == "" {
			return nil, "", "name one: " + family + ":VALUE"
		}
		if value == own || slices.Contains(have, value) {
			return &yes, "fleet", "the fleet lists it"
		}
		return &no, "fleet", "not among the values the fleet lists for this agent"
	case "tools":
		if value == "" {
			return nil, "", "name one set: tools:SET"
		}
		if s.setsErr != nil {
			return nil, "", "the worker's sets could not be read: " + s.setsErr.Error()
		}
		if !slices.Contains(s.sets, value) {
			return &no, "worker", "the worker has no such set"
		}
		if a.Access == "look" {
			return &no, "fleet", "look access: it takes no MCP servers"
		}
		return nil, "", "nobody says whether it takes MCP servers"
	}
	return nil, "", "nobody registered it"
}

// judge answers one question. Only a registered yes that no probe and nobody else denies is a yes.
func (s *sources) judge(a agent, capability string) Entry {
	e := Entry{Capability: capability, State: "unknown"}
	e.Registered, e.By, e.Why = s.declared(a, capability)
	match := func(rules []rule) bool {
		return slices.ContainsFunc(rules, func(r rule) bool { return r.matches(a, capability) })
	}
	family, value, _ := strings.Cut(capability, ":")
	named := value != "" || !slices.Contains([]string{"tools", "model", "effort"}, family)
	clash := false
	switch no := false; {
	case match(s.cfg.deny):
		e.Registered, e.By, e.Why = &no, "config", "register.deny refuses it"
	case !match(s.cfg.allow) || !named:
	case e.Registered == nil && family == "tools" && s.setsErr != nil: // the set may not exist
	case e.Registered == nil:
		yes := true
		e.Registered, e.By, e.Why = &yes, "config", "register.allow registers it"
	case !*e.Registered:
		clash = true
		e.Why = "register.allow says yes, but " + e.Why
	}
	if e.Registered != nil {
		e.State = "declared"
	}
	if p, ok := s.proofs[a.Name+" "+capability]; ok {
		e.Proof = &p
		old := s.cfg.Probes.MaxAgeDays > 0 && s.now.Sub(p.At) > time.Duration(s.cfg.Probes.MaxAgeDays)*24*time.Hour
		switch {
		case e.Registered == nil:
			e.Why += fmt.Sprintf("; probe %d answered %s, which registers nothing", p.Probe, clean(p.Verdict))
		case *e.Registered != p.Can:
			clash = true
			e.Why += fmt.Sprintf(", but probe %d says otherwise (%s)", p.Probe, clean(p.Verdict))
		case p.Can && old:
			e.Why += fmt.Sprintf("; probe %d agreed, too long ago to count", p.Probe)
		default:
			e.State = "verified"
			e.Why += fmt.Sprintf("; probe %d agrees", p.Probe)
		}
	}
	if clash {
		e.State = "contradicted"
	}
	e.May = e.Registered != nil && *e.Registered && !clash
	refuse := func(format string, v ...any) {
		if e.May {
			e.May, e.Why = false, e.Why+"; refused: "+fmt.Sprintf(format, v...)
		}
	}
	if s.probesErr != nil && slices.Contains([]string{"run", "files.write", "network"}, capability) {
		refuse("the fleet's probes could not be read, and one may say no")
	}
	if e.State != "verified" && s.cfg.mustVerify(capability) {
		refuse("require.verified wants a probe's yes")
	}
	if !a.Found && capability != "run" {
		refuse("it cannot run here: %s", a.missing())
	}
	return e
}

// Row is one agent with every capability that can be named without being asked.
type Row struct {
	Agent        string  `json:"agent"`
	Source       string  `json:"source"`
	Driver       string  `json:"driver"`
	Tier         string  `json:"tier"`
	Capabilities []Entry `json:"capabilities"`
}

func (s *sources) row(a agent) Row {
	names := slices.Clone(fixed)
	for _, v := range s.sets {
		names = append(names, "tools:"+v)
	}
	for _, l := range []struct {
		family, own string
		more        []string
	}{{"model:", a.Model, a.Models}, {"effort:", a.Effort, a.Efforts}} {
		for _, v := range append([]string{l.own}, l.more...) {
			if v != "" {
				names = append(names, l.family+v)
			}
		}
	}
	// What the human's config names beyond that.
	for _, r := range append(slices.Clone(s.cfg.allow), s.cfg.deny...) {
		bare := slices.Contains([]string{"tools", "model", "effort"}, r.capability)
		if !bare && r.matches(a, r.capability) {
			names = append(names, r.capability)
		}
	}
	r := Row{Agent: a.Name, Source: a.Source, Driver: a.Driver, Tier: a.Tier, Capabilities: []Entry{}}
	seen := map[string]bool{}
	for _, n := range names {
		if !seen[n] {
			seen[n] = true
			r.Capabilities = append(r.Capabilities, s.judge(a, n))
		}
	}
	return r
}
