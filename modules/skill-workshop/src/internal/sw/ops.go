package sw

import (
	"cmp"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"slices"
	"strconv"
	"strings"
)

// request is one call; every op uses the fields it names in MODULE.md.
type request struct {
	Op      string `json:"op"`
	Key     string `json:"key"`
	Path    string `json:"path"`
	Home    string `json:"home"`
	Replace bool   `json:"replace"`
	SHA256  string `json:"sha256"`
	Text    string `json:"text"`
	On      bool   `json:"on"`
	Trash   string `json:"trash"`
	Session string `json:"session"`
	Agent   string `json:"agent"`
	Place   string `json:"place"`
	Draft   int64  `json:"draft"`
}

const maxRequest = 1 << 20 // the core passes no more

var ops = []string{"list", "read", "config", "file", "look", "install", "edit", "remove", "switch", "trash", "restore",
	"agents", "sessions", "digest", "draft", "drafts", "show", "save", "reject"}

// handle answers one request. The list and the text of a skill are for every
// caller, as they are for every program on this machine. All else, above all
// what changes a skill or touches a session, is for the human only.
func handle(q request) (any, error) {
	c, err := loadConfig()
	if err != nil {
		return nil, err
	}
	switch q.Op {
	case "config":
		return c, nil
	case "list":
		l := installed(c)
		if c.Sources.Projects {
			l.withProjects(c)
		}
		return l, nil
	case "read":
		s, err := find(c, q.Key)
		if err != nil {
			return nil, err
		}
		return readSkill(c, s)
	}
	if !slices.Contains(ops, q.Op) {
		return nil, fail("invalid", "op must be one of %s", strings.Join(ops, ", "))
	}
	if !c.human() {
		return nil, fail("forbidden", "only the human changes skills, opens their files or works with drafts")
	}
	switch q.Op {
	case "file":
		s, err := find(c, q.Key)
		if err != nil {
			return nil, err
		}
		return readOne(s, q.Path)
	case "look":
		return look(c, q.Path, q.Home)
	case "trash":
		return map[string]any{"trash": trash(c)}, nil
	case "install", "edit", "remove", "switch", "restore":
		var data any
		err := locked(func() (err error) { data, err = change(c, q); return })
		return data, err
	}
	return draftOp(c, q)
}

func (l *Listing) withProjects(c Config) {
	b, err := newBus()
	if err != nil {
		return // without the grant there are simply no project skills
	}
	past, err := b.history(c)
	if err != nil {
		l.Warnings = append(l.Warnings, "skills of projects are not listed: "+err.Error())
		return
	}
	l.projects(past)
}

// find is the skill with this key. A key is looked up in the list and never
// taken apart into a path.
func find(c Config, key string) (Skill, error) {
	l := installed(c)
	if strings.HasPrefix(key, "project:") && c.Sources.Projects {
		l.withProjects(c)
	}
	i := slices.IndexFunc(l.Skills, func(s Skill) bool { return s.Key == key })
	if i < 0 {
		return Skill{}, fail("not_found", "no skill %q; list shows the keys", cut(oneLine(key), 200))
	}
	return l.Skills[i], nil
}

// change runs one operation that writes into an agent's directory.
func change(c Config, q request) (any, error) {
	switch q.Op {
	case "install":
		from := localPath(strings.TrimSpace(q.Path))
		if from == "" {
			return nil, fail("invalid", "the folder must be an absolute path")
		}
		h, err := homeFor(c, q.Home, strings.HasPrefix(from, "/mnt/"))
		if err != nil {
			return nil, err
		}
		k, err := load(c, from)
		if err != nil {
			return nil, err
		}
		if k.Problem != "" {
			return nil, fail("invalid", "%s", k.Problem)
		}
		if q.SHA256 != "" && q.SHA256 != k.SHA256 {
			return nil, fail("conflict", "the folder changed since you looked; look again before installing")
		}
		trashed, err := put(h, k.front.name, k.blobs, q.Replace)
		if err != nil {
			return nil, err
		}
		return done("installed", h, k.front.name, trashed, map[string]any{"files": len(k.blobs), "left_out": k.LeftOut}), nil
	case "restore":
		t, trashed, err := restore(c, q.Trash, q.Replace)
		if err != nil {
			return nil, err
		}
		return done("restored", home{Name: t.Home}, t.Folder, trashed, nil), nil
	}
	s, err := find(c, q.Key)
	if err != nil {
		return nil, err
	}
	h, err := homeFor(c, cmp.Or(s.Home, "-"), false)
	if err != nil || (q.Op == "switch") != (s.Source == "account") || s.Source == "project" {
		return nil, fail("invalid", "%s is a %s skill: personal ones can be edited and removed, account ones switched, project ones only read", q.Key, s.Source)
	}
	if q.Op == "switch" {
		if err := flip(h, s.Folder, q.On); err != nil {
			return nil, err
		}
		emit("switched", s.Key, fmt.Sprintf("account skill %s switched %s", s.Folder, map[bool]string{true: "on", false: "off"}[q.On]), map[string]any{"on": q.On})
		return map[string]any{"key": s.Key, "enabled": q.On}, nil
	}
	if q.Op == "edit" {
		if _, err := checkSkill(q.Text); err != nil {
			return nil, err
		}
	}
	r, err := workdirs(h)
	if err != nil {
		return nil, err
	}
	defer r.Close()
	if q.Op == "edit" {
		trashed, err := rewrite(r, h, s.Folder, []byte(q.Text), q.SHA256)
		if err != nil {
			return nil, err
		}
		return done("edited", h, s.Folder, trashed, nil), nil
	}
	if _, err := present(r, skillsDir+"/"+s.Folder); err != nil {
		return nil, err
	}
	trashed, err := discard(r, h, s.Folder, "removed")
	if err != nil {
		return nil, err
	}
	return done("removed", h, s.Folder, trashed, nil), nil
}

// done records a change and answers it.
func done(what string, h home, folder, trashed string, more map[string]any) map[string]any {
	data := map[string]any{"key": "personal:" + h.Name + ":" + folder, "done": what}
	if trashed != "" {
		data["trash"] = trashed
	}
	for k, v := range more {
		data[k] = v
	}
	emit(what, "personal:"+h.Name+":"+folder, fmt.Sprintf("skill %s %s (%s)", folder, what, h.Name), data)
	return data
}

func draftOp(c Config, q request) (any, error) {
	switch q.Op {
	case "drafts", "show", "save", "reject":
		dir, err := draftDir()
		if err != nil {
			return nil, err
		}
		if q.Op == "save" || q.Op == "reject" {
			var data any
			err := locked(func() (err error) { data, err = finish(c, dir, q); return })
			return data, err
		}
		all, note, err := settle(c, dir)
		if err != nil {
			return nil, err
		}
		if q.Op == "show" {
			i := slices.IndexFunc(all, func(d *Draft) bool { return d.ID == q.Draft })
			if i < 0 {
				return nil, fail("not_found", "no draft %d", q.Draft)
			}
			return map[string]any{"draft": all[i], "note": note}, nil
		}
		for i, d := range all {
			short := *d
			short.Text = ""
			all[i] = &short
		}
		return map[string]any{"drafts": all, "note": note}, nil
	}
	b, err := newBus()
	if err != nil {
		return nil, err
	}
	switch q.Op {
	case "agents":
		all, err := agents(c, b)
		return map[string]any{"agents": all, "default": c.Draft.Agent}, err
	case "sessions":
		past, err := b.history(c)
		if past == nil {
			past = []session{}
		}
		return map[string]any{"sessions": past}, err
	case "digest":
		text, err := prompt(c, b, q.Session)
		return map[string]any{"text": text, "bytes": len(text), "sha256": digestOf([]byte(text))}, err
	}
	d, err := begin(c, b, q.Session, q.Agent, q.Place, q.SHA256)
	return map[string]any{"draft": d}, err
}

// finish ends a draft: as a skill with the text the human read, or as nothing.
func finish(c Config, dir string, q request) (any, error) {
	d, err := oneDraft(dir, q.Draft)
	if err != nil {
		return nil, err
	}
	subject := fmt.Sprintf("draft/%d", d.ID)
	if q.Op == "reject" {
		if err := os.Remove(draftFile(dir, d.ID)); err != nil {
			return nil, err
		}
		emit("draft.rejected", subject, fmt.Sprintf("skill draft %d rejected", d.ID), map[string]any{"draft": d.ID, "session": d.Session})
		return map[string]any{"draft": d.ID, "done": "rejected"}, nil
	}
	if d.Status == draftWriting {
		return nil, fail("conflict", "draft %d is still being written", d.ID)
	}
	text := cmp.Or(q.Text, d.Text)
	f, err := checkSkill(text)
	if err != nil {
		return nil, err
	}
	h, err := homeFor(c, q.Home, d.Host == "windows")
	if err != nil {
		return nil, err
	}
	if _, err := put(h, f.name, []blob{{path: skillFile, data: []byte(text)}}, false); err != nil {
		if codeOf(err) == "conflict" {
			err = fail("conflict", "%s already has a skill named %s: change the name, or edit that skill", h.Name, f.name)
		}
		return nil, err
	}
	// The skill is in place; a draft that stays behind is only untidy.
	_ = os.Remove(draftFile(dir, d.ID))
	return done("installed", h, f.name, "", map[string]any{"draft": d.ID, "session": d.Session}), nil
}

// ---- entrypoints ---------------------------------------------------------------------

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
	raw, err := io.ReadAll(io.LimitReader(in, maxRequest+1))
	if err == nil && (len(raw) > maxRequest || json.Unmarshal(raw, &q) != nil) {
		err = fail("invalid", "the api entrypoint reads one JSON request on stdin, for example {\"op\":\"list\"}")
	}
	var data any
	if err == nil {
		data, err = handle(q)
	}
	doc, code := document(q.Op, data, err)
	_, _ = out.Write(doc)
	return code
}

const help = `skill-workshop — the skills of the coding agent on this machine, and new ones from past sessions

  list                                  installed skills with their keys
  read KEY                              one skill's SKILL.md
 for the human only:
  file KEY PATH                         another file of a skill
  look FOLDER [--home H]                what a folder holds and what installing it would change
  install FOLDER [--home H] [--replace] copy a skill's folder into the agent's directory
  edit KEY                              replace a personal skill's SKILL.md with stdin
  remove KEY                            move a personal skill to the trash
  on KEY | off KEY                      an account skill in new sessions
  trash                                 what was removed, replaced or edited
  restore TRASH [--replace]             put it back
  agents                                who can write drafts, and where a session given to them goes
  sessions                              past sessions to choose from
  digest SESSION                        exactly what an agent would get
  draft SESSION [--agent A]             give a session to an agent, which writes a draft
  drafts | show N                       drafts, and one with its text
  save N [--home H]                     make a draft a skill
  reject N                              drop a draft
  config                                the merged config as JSON

  --json before the command prints the api entrypoint's JSON document.
  Through the core, stdin needs: kombinat module run --stdin skill-workshop -- edit KEY
  Exit codes: 0 ok, 1 internal, 2 invalid, 3 not found, 4 conflict, 5 config, 6 refused, 7 forbidden.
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
	if err == nil && q.Op == "edit" {
		var raw []byte
		raw, err = io.ReadAll(io.LimitReader(in, maxRequest))
		q.Text = string(raw)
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
		fmt.Fprintln(errOut, "skill-workshop:", printable(err.Error()))
	default:
		show(out, data)
	}
	return code
}

func parse(args []string) (request, error) {
	q := request{Op: args[0]}
	verbs := map[string][]*string{
		"list": {}, "config": {}, "trash": {}, "agents": {}, "sessions": {}, "drafts": {},
		"read": {&q.Key}, "edit": {&q.Key}, "remove": {&q.Key}, "on": {&q.Key}, "off": {&q.Key}, "file": {&q.Key, &q.Path},
		"look": {&q.Path}, "install": {&q.Path}, "restore": {&q.Trash}, "digest": {&q.Session}, "draft": {&q.Session},
	}
	var number string
	for _, v := range []string{"show", "save", "reject"} {
		verbs[v] = []*string{&number}
	}
	want, known := verbs[q.Op]
	if !known {
		return q, fail("invalid", "unknown command %q; see help", args[0])
	}
	allowed := map[string]string{"look": "--home", "install": "--home --replace", "restore": "--replace", "draft": "--agent", "save": "--home"}[q.Op]
	var words []string
	for i := 1; i < len(args); i++ {
		if !strings.HasPrefix(args[i], "--") {
			words = append(words, args[i])
			continue
		}
		if !slices.Contains(strings.Fields(allowed), args[i]) {
			return q, fail("invalid", "%s does not take %s; see help", q.Op, args[i])
		}
		if args[i] == "--replace" {
			q.Replace = true
			continue
		}
		if i+1 == len(args) || args[i+1] == "" {
			return q, fail("invalid", "%s needs a value", args[i])
		}
		if i++; args[i-1] == "--home" {
			q.Home = args[i]
		} else {
			q.Agent = args[i]
		}
	}
	if len(words) != len(want) {
		return q, fail("invalid", "%s takes %d argument(s); see help", q.Op, len(want))
	}
	for i, w := range words {
		*want[i] = w
	}
	if number != "" {
		n, err := strconv.ParseInt(number, 10, 64)
		if err != nil {
			return q, fail("invalid", "%s takes a draft's number", q.Op)
		}
		q.Draft = n
	}
	if q.Op == "on" || q.Op == "off" {
		q.On, q.Op = q.Op == "on", "switch"
	}
	return q, nil
}

func show(out io.Writer, data any) {
	say := func(format string, a ...any) { fmt.Fprintln(out, printable(fmt.Sprintf(format, a...))) }
	switch d := data.(type) {
	case Listing:
		for _, s := range d.Skills {
			state := ""
			if s.Enabled != nil && !*s.Enabled {
				state = " (off)"
			}
			say("%s%s\n    %s", s.Key, state, cut(cmp.Or(s.Problem, s.Description), 160))
		}
		if len(d.Skills) == 0 {
			say("no skills")
		}
		for _, w := range d.Warnings {
			say("! %s", w)
		}
		return
	case map[string]any:
		switch {
		case d["text"] != nil:
			say("%s", d["text"])
			return
		case d["trash"] != nil && d["done"] == nil:
			for _, t := range d["trash"].([]Trashed) {
				say("%s  %s\n    %s", t.ID, t.Action, cut(t.Description, 160))
			}
			return
		case d["agents"] != nil:
			for _, a := range d["agents"].([]Agent) {
				say("%-24s %-9s %s", a.Name, a.Place, a.Refused)
			}
			return
		case d["sessions"] != nil:
			for _, s := range d["sessions"].([]session) {
				say("%s  %-16s %s", s.ID, s.Project, line(s.Title, 100))
			}
			return
		case d["drafts"] != nil:
			for _, x := range d["drafts"].([]*Draft) {
				say("%-4d %-8s %s", x.ID, x.Status, cut(cmp.Or(x.Error, x.Name, x.Title), 160))
			}
			if d["note"] != "" {
				say("! %s", d["note"])
			}
			return
		case d["draft"] != nil && d["done"] == nil:
			x := d["draft"].(*Draft)
			say("draft %d %s, %s (%s) %s\n%s", x.ID, x.Status, x.Agent, x.Place, x.Error, x.Text)
			return
		}
	}
	raw, _ := json.MarshalIndent(data, "", "  ")
	say("%s", raw)
}
