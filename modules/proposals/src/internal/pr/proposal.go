package pr

import (
	"fmt"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

var (
	Horizons   = []string{"continue", "new"}
	Efforts    = []string{"S", "M", "L", "XL"}
	AgentHints = []string{"code", "research", "write", "ops", "art", "human"}
	tagRe      = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,31}$`)
	stopWords  = map[string]bool{"a": true, "an": true, "the": true, "of": true, "for": true, "to": true, "and": true, "in": true, "on": true, "with": true, "into": true, "from": true}
)

// Limits of a proposal's fields, in characters.
const (
	maxTitle, minTitle = 120, 3
	maxSummary         = 2000
	maxWhy             = 1000
	maxFirstStep       = 500
	maxTags, maxTag    = 8, 32
	maxSources, maxSrc = 8, 200
	maxComment         = 2000
	maxReason          = 500
	minReason          = 3
	maxProject         = 4096
)

// checkProject takes a project directory only in the dispatcher's --dir
// shape: an absolute, clean path of printable UTF-8. Where it may be is the
// worker's workdir.roots to say.
func checkProject(p string) error {
	switch {
	case len(p) > maxProject || !utf8.ValidString(p):
		return fmt.Errorf("project must be a path of at most %d bytes of UTF-8", maxProject)
	case !filepath.IsAbs(p) || filepath.Clean(p) != p:
		return fmt.Errorf("project %q must be an absolute, clean path", p)
	case strings.IndexFunc(p, unicode.IsControl) >= 0:
		return fmt.Errorf("project must not hold control characters")
	}
	return nil
}

// resolveProject maps an agent's project to one of the repositories its run's
// pack named: the absolute path, its ~/ form, or a base name unique among
// them. ok is false when the value names none of them.
func resolveProject(v string, listed []string) (string, bool) {
	v = strings.TrimSpace(v)
	if v == "" {
		return "", true
	}
	if t := strings.TrimRight(v, "/"); t != "" {
		v = t
	}
	for _, p := range listed {
		if v == p || v == homeShort(p) {
			return p, true
		}
	}
	found := ""
	for _, p := range listed {
		if filepath.Base(p) == v {
			if found != "" {
				return "", false
			}
			found = p
		}
	}
	return found, found != ""
}

func text(key, s string, max int, multiline bool) (string, error) {
	if !utf8.ValidString(s) {
		return "", fmt.Errorf("%s is not valid UTF-8", key)
	}
	s = strings.TrimSpace(strings.ReplaceAll(s, "\r", ""))
	for _, r := range s {
		if r == '\n' && multiline {
			continue
		}
		if r == '\t' {
			continue
		}
		if unicode.IsControl(r) {
			return "", fmt.Errorf("%s holds a control character", key)
		}
	}
	if n := utf8.RuneCountInString(s); n > max {
		return "", fmt.Errorf("%s is %d characters, at most %d", key, n, max)
	}
	return s, nil
}

// Clean checks and normalizes fields in place. strict is for an agent's
// answer: then every descriptive field must be there.
func Clean(f *Fields, cfg *Config, strict bool) error {
	var err error
	if f.Title, err = text("title", f.Title, maxTitle, false); err != nil {
		return err
	}
	if utf8.RuneCountInString(f.Title) < minTitle {
		return fmt.Errorf("title needs at least %d characters", minTitle)
	}
	for _, t := range []struct {
		key string
		v   *string
		max int
	}{{"summary", &f.Summary, maxSummary}, {"why", &f.Why, maxWhy}, {"first_step", &f.FirstStep, maxFirstStep}} {
		if *t.v, err = text(t.key, *t.v, t.max, true); err != nil {
			return err
		}
		if strict && *t.v == "" {
			return fmt.Errorf("%s is missing", t.key)
		}
	}
	f.Category = strings.ToLower(strings.TrimSpace(f.Category))
	if !cfg.categoryMap[f.Category] {
		return fmt.Errorf("category %q is not one of %s", f.Category, strings.Join(cfg.CategoryNames(), ", "))
	}
	f.Horizon = strings.ToLower(strings.TrimSpace(f.Horizon))
	if (f.Horizon != "" || strict) && !slices.Contains(Horizons, f.Horizon) {
		return fmt.Errorf("horizon %q is not one of %s", f.Horizon, strings.Join(Horizons, ", "))
	}
	f.Effort = strings.ToUpper(strings.TrimSpace(f.Effort))
	if (f.Effort != "" || strict) && !slices.Contains(Efforts, f.Effort) {
		return fmt.Errorf("effort %q is not one of %s", f.Effort, strings.Join(Efforts, ", "))
	}
	if f.Impact < 0 || f.Impact > 5 || (strict && f.Impact == 0) {
		return fmt.Errorf("impact %d is not 1–5", f.Impact)
	}
	f.AgentHint = strings.ToLower(strings.TrimSpace(f.AgentHint))
	if f.AgentHint != "" && !slices.Contains(AgentHints, f.AgentHint) {
		return fmt.Errorf("agent_hint %q is not one of %s", f.AgentHint, strings.Join(AgentHints, ", "))
	}
	tags := []string{}
	for _, t := range f.Tags {
		t = strings.Join(strings.Fields(strings.ToLower(t)), "-")
		if t == "" || slices.Contains(tags, t) {
			continue
		}
		if !tagRe.MatchString(t) {
			return fmt.Errorf("tag %q: want lowercase letters, digits and dashes, at most %d", t, maxTag)
		}
		tags = append(tags, t)
	}
	if len(tags) > maxTags {
		return fmt.Errorf("%d tags, at most %d", len(tags), maxTags)
	}
	f.Tags = tags
	srcs := []string{}
	for _, s := range f.Sources {
		if s, err = text("source", s, maxSrc, false); err != nil {
			return err
		}
		if s != "" && !slices.Contains(srcs, s) {
			srcs = append(srcs, s)
		}
	}
	if len(srcs) > maxSources {
		return fmt.Errorf("%d sources, at most %d", len(srcs), maxSources)
	}
	f.Sources = srcs
	if f.Project != "" {
		if err := checkProject(f.Project); err != nil {
			return err
		}
	}
	return nil
}

// titleWords is a title reduced to its meaningful lowercase words.
func titleWords(s string) []string {
	words := strings.FieldsFunc(strings.ToLower(s), func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) })
	out := words[:0]
	for _, w := range words {
		if !stopWords[w] {
			out = append(out, w)
		}
	}
	return out
}

// SameTitle reports whether two titles say the same thing: the same words
// after dropping case, punctuation and filler, or sets of at least three words
// that share four fifths.
func SameTitle(a, b string) bool {
	wa, wb := titleWords(a), titleWords(b)
	if len(wa) == 0 || len(wb) == 0 {
		return strings.EqualFold(strings.TrimSpace(a), strings.TrimSpace(b))
	}
	if strings.Join(wa, " ") == strings.Join(wb, " ") {
		return true
	}
	sa, sb := map[string]bool{}, map[string]bool{}
	for _, w := range wa {
		sa[w] = true
	}
	for _, w := range wb {
		sb[w] = true
	}
	if len(sa) < 3 || len(sb) < 3 {
		return false
	}
	inter := 0
	for w := range sa {
		if sb[w] {
			inter++
		}
	}
	union := len(sa) + len(sb) - inter
	return inter*5 >= union*4
}

// knownTitle names an earlier proposal (live or purged) that title repeats.
func (d *storeDoc) knownTitle(title string) string {
	for _, p := range d.Proposals {
		if SameTitle(p.Title, title) {
			return fmt.Sprintf("proposal %d", p.ID)
		}
	}
	for _, t := range d.Tombstones {
		if SameTitle(t.Title, title) {
			return fmt.Sprintf("purged proposal %d", t.ID)
		}
	}
	return ""
}

// event is one proposals.* entry for the core's log, sent after the state is
// written.
type event struct {
	Action, Subject, Summary string
	Payload                  map[string]any
}

func short(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	r := []rune(s)
	return string(r[:n-1]) + "…"
}

// isHuman reports whether an actor name stands for the human.
func (m *Module) isHuman(actor string) bool {
	return actor == "local" || slices.Contains(m.Cfg.Gates.HumanActors, actor)
}

func (m *Module) needHuman(what string) error {
	if !m.Human {
		return fail(exitDenied, "only the human decides on proposals: %s is for the actors of gates.human_actors, not %q", what, m.Actor)
	}
	return nil
}

// Add puts a proposal on the list as new. Anyone may; only the human names a
// project by hand (an agent's comes from its run, DECISIONS.md 52).
func (m *Module) Add(f Fields) (*Proposal, error) {
	if f.Project != "" && !m.Human {
		return nil, fail(exitDenied, "only the human sets a proposal's project by hand: --project is for the actors of gates.human_actors, not %q", m.Actor)
	}
	if err := Clean(&f, &m.Cfg, false); err != nil {
		return nil, fail(exitUsage, "%v", err)
	}
	var p *Proposal
	err := m.Store.Update(func(d *storeDoc) (bool, error) {
		t := now()
		p = &Proposal{ID: d.NextID, Fields: f, Status: StatusNew, ProposedBy: m.Actor, Created: t, Updated: t}
		d.NextID++
		d.Proposals = append(d.Proposals, p)
		data := map[string]any{"title": p.Title, "category": p.Category}
		if p.Project != "" {
			data["project"] = p.Project
		}
		d.record(m.Actor, "add", p.ID, 0, data)
		d.trim(m.Cfg.Keep.Runs, m.Cfg.Keep.History)
		return true, nil
	})
	if err != nil {
		return nil, err
	}
	m.emit(event{"added", subj(p.ID), fmt.Sprintf("proposal %d added: %s", p.ID, short(p.Title, 80)),
		map[string]any{"proposal": p.ID, "title": p.Title, "category": p.Category, "proposed_by": p.ProposedBy, "project": p.Project}})
	return p, nil
}

func subj(id int64) string { return fmt.Sprintf("proposal/%d", id) }

// Change holds the fields an edit sets; nil fields stay.
type Change struct {
	Title, Summary, Why, FirstStep, Category, Horizon, Effort, AgentHint, Project *string
	Impact                                                                        *int
	Tags, Sources                                                                 *[]string
}

// Edit changes fields of a proposal. Only the human may; the first edit of a
// proposal someone else made keeps its original.
func (m *Module) Edit(id int64, c Change) (*Proposal, map[string]any, error) {
	if err := m.needHuman("edit"); err != nil {
		return nil, nil, err
	}
	var p *Proposal
	diff := map[string]any{}
	err := m.Store.Update(func(d *storeDoc) (bool, error) {
		if p = d.find(id); p == nil {
			return false, fail(exitNotFound, "no proposal %d", id)
		}
		if p.Status == StatusTaken || p.Status == StatusDone {
			return false, fail(exitConflict, "proposal %d is %s: the dispatcher holds it", id, p.Status)
		}
		f := p.Fields
		f.Tags, f.Sources = slices.Clone(p.Tags), slices.Clone(p.Sources)
		set := func(dst *string, v *string) {
			if v != nil {
				*dst = *v
			}
		}
		set(&f.Title, c.Title)
		set(&f.Summary, c.Summary)
		set(&f.Why, c.Why)
		set(&f.FirstStep, c.FirstStep)
		set(&f.Category, c.Category)
		set(&f.Horizon, c.Horizon)
		set(&f.Effort, c.Effort)
		set(&f.AgentHint, c.AgentHint)
		set(&f.Project, c.Project)
		if c.Impact != nil {
			f.Impact = *c.Impact
		}
		if c.Tags != nil {
			f.Tags = *c.Tags
		}
		if c.Sources != nil {
			f.Sources = *c.Sources
		}
		if err := Clean(&f, &m.Cfg, false); err != nil {
			return false, fail(exitUsage, "%v", err)
		}
		pairs := []struct {
			k    string
			a, b any
		}{
			{"title", p.Title, f.Title}, {"summary", p.Summary, f.Summary}, {"why", p.Why, f.Why},
			{"first_step", p.FirstStep, f.FirstStep}, {"category", p.Category, f.Category},
			{"horizon", p.Horizon, f.Horizon}, {"effort", p.Effort, f.Effort}, {"impact", p.Impact, f.Impact},
			{"agent_hint", p.AgentHint, f.AgentHint}, {"tags", p.Tags, f.Tags}, {"sources", p.Sources, f.Sources},
			{"project", p.Project, f.Project},
		}
		for _, x := range pairs {
			if fmt.Sprint(x.a) != fmt.Sprint(x.b) {
				diff[x.k] = map[string]any{"before": x.a, "after": x.b}
			}
		}
		if len(diff) == 0 {
			return false, fail(exitUsage, "nothing to change")
		}
		if p.Original == nil && !m.isHuman(p.ProposedBy) {
			orig := p.Fields
			p.Original = &orig
		}
		p.Fields, p.Updated = f, now()
		d.record(m.Actor, "edit", p.ID, 0, map[string]any{"title": p.Title, "category": p.Category, "changes": diff})
		d.trim(m.Cfg.Keep.Runs, m.Cfg.Keep.History)
		return true, nil
	})
	if err != nil {
		return nil, nil, err
	}
	keys := make([]string, 0, len(diff))
	for k := range diff {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	m.emit(event{"edited", subj(id), fmt.Sprintf("proposal %d edited: %s", id, strings.Join(keys, ", ")),
		map[string]any{"proposal": id, "changes": diff, "proposed_by": p.ProposedBy}})
	return p, diff, nil
}

// Comment adds a note to a proposal. Anyone may.
func (m *Module) Comment(id int64, body string) (*Proposal, error) {
	body, err := text("comment", body, maxComment, true)
	if err != nil {
		return nil, fail(exitUsage, "%v", err)
	}
	if body == "" {
		return nil, fail(exitUsage, "a comment needs text")
	}
	var p *Proposal
	err = m.Store.Update(func(d *storeDoc) (bool, error) {
		if p = d.find(id); p == nil {
			return false, fail(exitNotFound, "no proposal %d", id)
		}
		p.Comments = append(p.Comments, Comment{Actor: m.Actor, At: now(), Text: body})
		d.record(m.Actor, "comment", p.ID, 0, map[string]any{"title": p.Title, "text": body})
		d.trim(m.Cfg.Keep.Runs, m.Cfg.Keep.History)
		return true, nil
	})
	if err != nil {
		return nil, err
	}
	m.emit(event{"commented", subj(id), fmt.Sprintf("proposal %d: comment by %s", id, m.Actor),
		map[string]any{"proposal": id, "text": body}})
	return p, nil
}

// decide moves a proposal from one of from to to, for the human only.
func (m *Module) decide(id int64, verb string, from []string, to, reason string) (*Proposal, error) {
	if err := m.needHuman(verb); err != nil {
		return nil, err
	}
	reason, err := text("reason", reason, maxReason, true)
	if err != nil {
		return nil, fail(exitUsage, "%v", err)
	}
	var p *Proposal
	err = m.Store.Update(func(d *storeDoc) (bool, error) {
		if p = d.find(id); p == nil {
			return false, fail(exitNotFound, "no proposal %d", id)
		}
		if !slices.Contains(from, p.Status) {
			return false, fail(exitConflict, "proposal %d is %s; %s takes one that is %s", id, p.Status, verb, strings.Join(from, " or "))
		}
		if verb == "reject" && !m.isHuman(p.ProposedBy) && utf8.RuneCountInString(reason) < minReason {
			return false, fail(exitUsage, "say why (--reason, at least %d characters): %s proposed it and learns from the reason", minReason, p.ProposedBy)
		}
		p.Status, p.Updated = to, now()
		if to == StatusNew {
			p.DecidedBy, p.DecidedAt, p.Reason = "", "", ""
		} else {
			p.DecidedBy, p.DecidedAt, p.Reason = m.Actor, p.Updated, reason
		}
		data := map[string]any{"title": p.Title, "category": p.Category, "proposed_by": p.ProposedBy}
		if reason != "" {
			data["reason"] = reason
		}
		d.record(m.Actor, verb, p.ID, 0, data)
		d.trim(m.Cfg.Keep.Runs, m.Cfg.Keep.History)
		return true, nil
	})
	if err != nil {
		return nil, err
	}
	payload := map[string]any{"proposal": id, "title": p.Title, "category": p.Category, "proposed_by": p.ProposedBy, "status": to}
	if reason != "" {
		payload["reason"] = reason
	}
	past := map[string]string{"approve": "approved", "reject": "rejected", "reopen": "reopened"}[verb]
	m.emit(event{past, subj(id), fmt.Sprintf("proposal %d %s: %s", id, past, short(p.Title, 80)), payload})
	return p, nil
}

func (m *Module) Approve(id int64) (*Proposal, error) {
	return m.decide(id, "approve", []string{StatusNew}, StatusApproved, "")
}

func (m *Module) Reject(id int64, reason string) (*Proposal, error) {
	return m.decide(id, "reject", []string{StatusNew, StatusApproved}, StatusRejected, reason)
}

func (m *Module) Reopen(id int64) (*Proposal, error) {
	return m.decide(id, "reopen", []string{StatusApproved, StatusRejected}, StatusNew, "")
}

// Purge removes a rejected proposal and keeps its tombstone.
func (m *Module) Purge(id int64) (*Tombstone, error) {
	if err := m.needHuman("purge"); err != nil {
		return nil, err
	}
	var t *Tombstone
	err := m.Store.Update(func(d *storeDoc) (bool, error) {
		p := d.find(id)
		if p == nil {
			return false, fail(exitNotFound, "no proposal %d", id)
		}
		if p.Status != StatusRejected {
			return false, fail(exitConflict, "proposal %d is %s; only a rejected proposal can be purged (reject it with a reason first)", id, p.Status)
		}
		t = &Tombstone{ID: p.ID, Title: p.Title, Category: p.Category, ProposedBy: p.ProposedBy, Reason: p.Reason, PurgedAt: now()}
		d.Tombstones = append(d.Tombstones, t)
		d.Proposals = slices.DeleteFunc(d.Proposals, func(x *Proposal) bool { return x.ID == id })
		d.record(m.Actor, "purge", id, 0, map[string]any{"title": t.Title, "category": t.Category, "reason": t.Reason})
		d.trim(m.Cfg.Keep.Runs, m.Cfg.Keep.History)
		return true, nil
	})
	if err != nil {
		return nil, err
	}
	m.emit(event{"purged", subj(id), fmt.Sprintf("proposal %d purged: %s", id, short(t.Title, 80)),
		map[string]any{"proposal": id, "title": t.Title, "category": t.Category, "reason": t.Reason}})
	return t, nil
}
