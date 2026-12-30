package pj

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strings"
)

// request is one call; every op uses the fields it names in MODULE.md.
type request struct {
	Op      string          `json:"op"`
	Name    string          `json:"name"`
	Card    json.RawMessage `json:"card"`
	Confirm bool            `json:"confirm"`
	Stamp   string          `json:"stamp"`
	Text    *string         `json:"text"`
	Dir     string          `json:"dir"`
}

const maxRequest = 256 << 10

var (
	nameRe = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)
	ops    = []string{"list", "show", "set", "next", "confirm", "reject", "remove", "match", "rules", "config"}
)

func handle(q request) (any, error) {
	c, err := loadConfig()
	if err != nil {
		return nil, err
	}
	if !slices.Contains(ops, q.Op) {
		return nil, fail("invalid", "op must be one of %s", strings.Join(ops, ", "))
	}
	if q.Op == "config" {
		return c, nil
	}
	s, err := newStore()
	if err != nil {
		return nil, err
	}
	switch q.Op {
	case "list":
		all, err := s.load()
		if err != nil {
			return nil, err
		}
		out := []View{}
		for _, p := range sorted(all) {
			out = append(out, p.view())
		}
		return map[string]any{"projects": out, "human": c.human()}, nil
	case "match", "rules":
		return ask(c, s, q)
	}
	if len(q.Name) > 60 || !nameRe.MatchString(q.Name) {
		return nil, fail("invalid", "a name has small letters, digits and single hyphens, at most 60")
	}
	if !c.human() && (q.Op == "confirm" || q.Op == "reject" || q.Op == "remove" || q.Op == "set" && q.Confirm) {
		return nil, fail("forbidden", "only the human confirms, rejects or removes a project")
	}
	if q.Op == "show" {
		all, err := s.load()
		if err != nil {
			return nil, err
		}
		p, err := find(all, q.Name)
		if err != nil {
			return nil, err
		}
		return map[string]any{"project": p.view()}, nil
	}
	return change(c, s, q)
}

func find(all map[string]*Project, name string) (*Project, error) {
	if p := all[name]; p != nil {
		return p, nil
	}
	return nil, fail("not_found", "no project %q", name)
}

// change runs an op that writes and tells the log what happened.
func change(c Config, s store, q request) (any, error) {
	var p *Project
	did := []string{} // events, sent once the file is saved
	err := s.update(func(all map[string]*Project) error {
		var err error
		if q.Op == "set" {
			p, err = set(c, all, q, &did)
			return err
		}
		if p, err = find(all, q.Name); err != nil {
			return err
		}
		switch q.Op {
		case "next":
			if q.Text == nil {
				return fail("invalid", "next needs a text; an empty one clears the step")
			}
			return p.step(*q.Text, &did)
		case "remove":
			delete(all, q.Name)
			did = append(did, "removed")
			return nil
		}
		if err := p.seen(q.Stamp); err != nil {
			return err
		}
		if q.Op == "reject" {
			if p.Live == nil {
				delete(all, q.Name)
			}
			p.Draft, p.DraftBy, p.DraftAt = nil, "", ""
			did = append(did, "rejected")
			return nil
		}
		if err := clash(all, q.Name, *p.Draft); err != nil {
			return err
		}
		p.enforce(*p.Draft)
		did = append(did, "confirmed")
		return nil
	})
	if err != nil {
		return nil, err
	}
	for _, d := range did {
		emit(d, q.Name, map[string]string{"proposed": "Project card proposed", "confirmed": "Project card confirmed", "rejected": "Proposal rejected",
			"removed": "Project removed", "next": "Next step changed"}[d]+": "+q.Name)
	}
	if p.Live == nil && p.Draft == nil || q.Op == "remove" {
		return map[string]any{"removed": q.Name}, nil
	}
	return map[string]any{"project": p.view()}, nil
}

func set(c Config, all map[string]*Project, q request, did *[]string) (*Project, error) {
	var patch Patch
	dec := json.NewDecoder(bytes.NewReader(q.Card))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&patch); err != nil {
		return nil, fail("invalid", "the card is not valid JSON of the known fields: %v", err)
	}
	if patch == (Patch{}) {
		return nil, fail("invalid", "the card is empty")
	}
	p := all[q.Name]
	if p == nil {
		if len(all) >= c.Limits.Projects {
			return nil, fail("invalid", "there are %d projects already (limits.projects)", len(all))
		}
		if !patch.touchesCard() {
			return nil, fail("not_found", "no project %q", q.Name)
		}
		p = &Project{Name: q.Name}
	}
	if q.Stamp != "" {
		if err := p.seen(q.Stamp); err != nil {
			return nil, err
		}
	}
	if patch.touchesCard() {
		// The human's own edit starts from the card in force, unless a proposal was opened by its stamp.
		base := Card{}
		if p.Draft != nil && (!q.Confirm || q.Stamp != "") {
			base = *p.Draft
		} else if p.Live != nil {
			base = *p.Live
		}
		card, err := patch.apply(base)
		if err != nil {
			return nil, err
		}
		if err := clash(all, q.Name, card); err != nil {
			return nil, err
		}
		switch {
		case q.Confirm:
			kept, by, at := p.Draft, p.DraftBy, p.DraftAt
			p.enforce(card)
			if q.Stamp == "" && kept != nil && !same(kept, p.Live) {
				p.Draft, p.DraftBy, p.DraftAt = kept, by, at // nobody has decided about it yet
			}
			*did = append(*did, "confirmed")
		case same(&card, p.Live):
			p.Draft, p.DraftBy, p.DraftAt = nil, "", ""
		case !same(&card, p.Draft):
			p.Draft, p.DraftBy, p.DraftAt = &card, actor(), now()
			*did = append(*did, "proposed")
		}
	}
	if patch.Next != nil {
		if err := p.step(*patch.Next, did); err != nil {
			return nil, err
		}
	}
	all[q.Name] = p
	return p, nil
}

func (p *Project) enforce(c Card) {
	p.Live, p.LiveAt = &c, now()
	p.Draft, p.DraftBy, p.DraftAt = nil, "", ""
}

func (p *Project) step(s string, did *[]string) error {
	s, err := text("next", s, maxText)
	if err != nil {
		return err
	}
	if s != p.Next {
		p.Next, p.NextBy, p.NextAt = s, actor(), now()
		*did = append(*did, "next")
	}
	return nil
}

// seen refuses a decision about a proposal that is gone or was changed since it was read.
func (p *Project) seen(stamp string) error {
	if p.Draft == nil {
		return fail("conflict", "%s has no proposal", p.Name)
	}
	if stamp != "" && stamp != p.Draft.stamp() {
		return fail("conflict", "the proposal for %s has changed; read it again", p.Name)
	}
	return nil
}

// clash refuses a folder that another confirmed project has: a match would be a guess.
func clash(all map[string]*Project, name string, c Card) error {
	for _, o := range sorted(all) {
		if o.Name == name || o.Live == nil {
			continue
		}
		for _, f := range c.Folders {
			if slices.ContainsFunc(o.Live.Folders, func(x string) bool { return key(x) == key(f) }) {
				return fail("conflict", "%s already belongs to the project %s", f, o.Name)
			}
		}
	}
	return nil
}

// Rules is what an order needs to know about the directory it works in.
type Rules struct {
	Project    string `json:"project"`
	Title      string `json:"title"`
	Excluded   bool   `json:"excluded"`
	ExcludedBy string `json:"excluded_by"` // the project that closed the folder
	Closed     string `json:"closed"`      // the closed folder
	Text       string `json:"text"`
}

// ask answers match and rules; only cards in force count.
func ask(c Config, s store, q request) (any, error) {
	dir, err := localPath(q.Dir)
	if err != nil {
		return nil, err
	}
	all, err := s.load()
	if err != nil {
		return nil, err
	}
	at := placeAt(dir)
	var hit *Project
	folder, best, shut := "", 0, 0
	r := Rules{}
	for _, p := range sorted(all) {
		if p.Live == nil {
			continue
		}
		for _, f := range p.Live.Folders {
			if n := at.within(placeAt(f)); n > best {
				hit, folder, best = p, f, n
			}
		}
		for _, x := range p.Live.Exclude {
			if n := at.within(placeAt(x)); n > shut {
				r.Excluded, r.ExcludedBy, r.Closed, shut = true, p.Name, x, n
			}
		}
	}
	if hit != nil {
		r.Project, r.Title = hit.Name, hit.Live.Title
	}
	if q.Op == "match" {
		return map[string]any{"project": r.Project, "title": r.Title, "folder": folder}, nil
	}
	switch {
	case r.Excluded:
		r.Text = "This directory is closed to agents: " + bothPaths(r.Closed) + ". Change nothing here and tell the human."
	case hit != nil:
		r.Text = hit.Live.rules(hit.Name, c.Review.Hint)
	}
	return r, nil
}

func document(op string, data any, err error) ([]byte, int) {
	doc := map[string]any{"ok": err == nil, "op": op}
	code := 0
	if err != nil {
		doc["error"] = map[string]string{"code": codeOf(err), "message": err.Error()}
		code = exitCodes[codeOf(err)]
	} else {
		doc["data"] = data
	}
	var b strings.Builder
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(doc)
	return []byte(b.String()), code
}

// API answers one JSON request with one JSON document.
func API(in io.Reader, out io.Writer) int {
	var q request
	var data any
	raw, err := io.ReadAll(io.LimitReader(in, maxRequest))
	if err == nil && json.Unmarshal(raw, &q) != nil {
		err = fail("invalid", "the api entrypoint reads one JSON request on stdin, for example {\"op\":\"list\"}")
	}
	if err == nil {
		data, err = handle(q)
	}
	doc, code := document(q.Op, data, err)
	_, _ = out.Write(doc)
	return code
}

const help = `projects — a card per project: its folders, what agents may and must not do there, the next step

  list                      all projects
  show NAME                 the card in force, the proposal and its stamp
  set NAME                  propose a card, or a change of some fields: JSON on stdin (kombinat module run --stdin projects -- set NAME);
                            title, about, folders[], exclude[], may[], never[], knowledge[], next, shape (house, bug, cube, crack, tower)
  next NAME TEXT...         change the next step; needs no confirmation
  confirm NAME [STAMP]      put the proposal in force (human only)
  reject NAME [STAMP]       drop the proposal (human only)
  remove NAME               forget the project; its folders stay as they are (human only)
  match --dir PATH          the project a directory belongs to
  rules --dir PATH          the rules for an order that works there, and whether the directory is closed
  config                    the merged config as JSON

  --json before the command prints the api entrypoint's JSON document.
  Exit codes: 1 internal, 2 invalid, 4 not found, 5 config, 6 conflict, 7 human only.
`

// CLI turns VERB ARGS into a request and prints its answer.
func CLI(args []string, in io.Reader, out, errOut io.Writer) int {
	asJSON := len(args) > 0 && args[0] == "--json"
	if asJSON {
		args = args[1:]
	}
	if len(args) == 0 || args[0] == "help" || args[0] == "--help" || args[0] == "-h" {
		fmt.Fprint(out, help)
		return 0
	}
	q, err := parse(args)
	if err == nil && q.Op == "set" {
		q.Card, err = io.ReadAll(io.LimitReader(in, maxRequest))
	}
	var data any
	if err == nil {
		data, err = handle(q)
	}
	doc, code := document(q.Op, data, err)
	switch {
	case asJSON:
		_, _ = out.Write(doc)
	case err != nil:
		fmt.Fprintln(errOut, "projects:", err)
	default:
		show(out, data)
	}
	return code
}

func parse(args []string) (request, error) {
	q := request{Op: args[0]}
	rest := args[1:]
	switch {
	case (q.Op == "list" || q.Op == "config") && len(rest) == 0:
	case (q.Op == "show" || q.Op == "set" || q.Op == "remove") && len(rest) == 1:
		q.Name = rest[0]
	case (q.Op == "confirm" || q.Op == "reject") && (len(rest) == 1 || len(rest) == 2):
		q.Name = rest[0]
		if len(rest) == 2 {
			q.Stamp = rest[1]
		}
	case q.Op == "next" && len(rest) >= 2:
		s := strings.Join(rest[1:], " ")
		q.Name, q.Text = rest[0], &s
	case (q.Op == "match" || q.Op == "rules") && len(rest) == 2 && rest[0] == "--dir":
		q.Dir = rest[1]
	case slices.Contains(ops, q.Op):
		return q, fail("invalid", "wrong arguments for %s; see help", q.Op)
	default:
		return q, fail("invalid", "unknown command %q; see help", line(q.Op, 40))
	}
	return q, nil
}

func show(out io.Writer, data any) {
	switch d := data.(type) {
	case Config:
		raw, _ := json.Marshal(d)
		fmt.Fprintln(out, string(raw))
	case Rules:
		if d.Text == "" {
			d.Text = "no project here"
		}
		fmt.Fprintln(out, d.Text)
	case map[string]any:
		if all, ok := d["projects"].([]View); ok {
			if len(all) == 0 {
				fmt.Fprintln(out, "no projects yet")
			}
			for _, v := range all {
				state := "in force"
				if v.Live == nil {
					state = "waits for the human"
				} else if v.Draft != nil {
					state = "in force, a change waits for the human"
				}
				fmt.Fprintf(out, "%s: %s (%s)\n", v.Name, v.Title, state)
			}
		} else if v, ok := d["project"].(View); ok {
			fmt.Fprintf(out, "%s: %s\n", v.Name, v.Title)
			if v.Next != "" {
				fmt.Fprintln(out, "next step:", v.Next)
			}
			card(out, "in force", v.Live)
			card(out, "proposal "+v.Stamp+", not in force", v.Draft)
		} else if name, ok := d["removed"].(string); ok {
			fmt.Fprintln(out, "removed:", name)
		} else if d["project"] == "" {
			fmt.Fprintln(out, "no project here")
		} else {
			fmt.Fprintf(out, "%s: %s\n", d["project"], d["folder"])
		}
	}
}

func card(out io.Writer, head string, c *Card) {
	if c == nil {
		return
	}
	fmt.Fprintf(out, "\n== %s\n%s\n%s\nshape: %s\n", head, c.Title, c.About, c.Shape)
	for _, l := range []struct {
		key   string
		lines []string
	}{{"folders", c.Folders}, {"exclude", c.Exclude}, {"may", c.May}, {"never", c.Never}, {"knowledge", c.Knowledge}} {
		for _, s := range l.lines {
			fmt.Fprintf(out, "%s: %s\n", l.key, s)
		}
	}
}
