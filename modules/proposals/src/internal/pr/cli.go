package pr

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"text/tabwriter"
)

const (
	exitOK       = 0
	exitInternal = 1
	exitUsage    = 2
	exitNotFound = 3
	exitConflict = 4
	exitConfig   = 5
	exitDenied   = 7
)

type failure struct {
	code int
	msg  string
}

func (f failure) Error() string { return f.msg }

func fail(code int, format string, a ...any) error { return failure{code, fmt.Sprintf(format, a...)} }

func exitCode(err error) int {
	var f failure
	if errors.As(err, &f) {
		return f.code
	}
	return exitInternal
}

const help = `proposals — ideas for work: the proposer thinks them up, the human decides

  list [--status S|all] [--category C] [--grep TEXT] [--limit N]   proposals (default: new ones)
  show ID                          one proposal with its original, comments and history
  add TITLE --category C [FIELDS]  a proposal by hand; anyone may
  edit ID FIELDS                   change fields (human only; keeps someone else's original)
  comment ID TEXT                  a note on a proposal; anyone may
  approve ID                       new → approved (human only)
  reject ID [--reason TEXT]        new or approved → rejected (human only; a reason is required
                                   for a proposal someone else made, so the proposer learns)
  reopen ID                        approved or rejected → new (human only)
  purge ID                         remove a rejected proposal; its title and reason stay
  propose [--count N] [--focus TEXT] [--agent NAME]   start a proposer run through the worker
  runs [--limit N]                 proposer runs, newest first
  run ID                           one run: manifest, lenses, kept and skipped items
  pack [--count N] [--focus TEXT]  print the prompt a run would send now (human only)
  sync                             read finished answers from the worker
  tick                             sync, then start a run when proposer.every_hours says it is due
  status                           counts, the active run, the schedule
  config                           the merged config as JSON

  FIELDS: --title T --summary S --why W --first-step F --category C --horizon continue|new
          --effort S|M|L|XL --impact 1-5 --hint code|research|write|ops|art|human
          --tag T (repeat) --source S (repeat) --project DIR (absolute or ~/);
          edit --tags "", --sources "" and --project "" clear them.
  States: new, approved, rejected; taken and done belong to the dispatcher.
  --json before the command prints JSON. propose, sync and tick need the module bus (grants
  modules.call and events.read); list, show, runs and status read finished answers on the way.
  Exit codes: 0 ok, 1 internal, 2 usage, 3 not found, 4 conflict, 5 config, 7 forbidden.
`

// Module is one run of the cli with its config, state and caller.
type Module struct {
	Cfg   Config
	Store Store
	Bus   *Bus
	Root  string
	Actor string
	Human bool
	Logf  func(string, ...any)
}

func (m *Module) emit(e event) {
	if err := m.Bus.Emit(e); err != nil {
		m.Logf("event %s not recorded: %v", e.Action, err)
	}
}

type cli struct {
	m     *Module
	out   io.Writer
	stdin io.Reader
	json  bool
}

func setup(stderr io.Writer) (*Module, error) {
	cfg, err := LoadConfig(os.Getenv("KOMBINAT_CONFIG"))
	if err != nil {
		return nil, err
	}
	raw := os.Getenv("KOMBINAT_ACTOR")
	actor := raw
	if actor == "" {
		actor = "local"
	}
	data := os.Getenv("KOMBINAT_DATA")
	root := os.Getenv("KOMBINAT_ROOT")
	if root == "" && data != "" {
		// The core gives a module KOMBINAT_DATA = ROOT/var/modules/NAME.
		if abs, err := filepath.Abs(data); err == nil {
			if mods := filepath.Dir(abs); filepath.Base(mods) == "modules" && filepath.Base(filepath.Dir(mods)) == "var" {
				root = filepath.Dir(filepath.Dir(mods))
			}
		}
	}
	if root != "" {
		if r, err := filepath.EvalSymlinks(root); err == nil {
			root = r
		}
	}
	m := &Module{Cfg: cfg, Store: Store{Dir: data}, Bus: NewBus(), Root: root, Actor: actor,
		Logf: func(f string, a ...any) { fmt.Fprintf(stderr, "proposals: "+f+"\n", a...) }}
	m.Human = raw == "" || slices.Contains(cfg.Gates.HumanActors, raw)
	return m, nil
}

// Main is the cli entrypoint.
func Main(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	c := &cli{out: stdout, stdin: stdin}
	if len(args) > 0 && args[0] == "--json" {
		c.json, args = true, args[1:]
	}
	if len(args) == 0 || args[0] == "help" || args[0] == "--help" || args[0] == "-h" {
		fmt.Fprint(stdout, help)
		return exitOK
	}
	m, err := setup(stderr)
	if err == nil {
		c.m = m
		err = c.dispatch(args[0], args[1:])
	}
	if err == nil {
		return exitOK
	}
	fmt.Fprintln(stderr, "proposals:", err)
	return exitCode(err)
}

func (c *cli) dispatch(cmd string, args []string) error {
	switch cmd {
	case "config":
		return c.printJSON(c.m.Cfg)
	case "list":
		return c.list(args)
	case "show":
		return c.show(args)
	case "add":
		return c.add(args)
	case "edit":
		return c.edit(args)
	case "comment":
		return c.comment(args)
	case "approve", "reopen", "purge":
		return c.verdict(cmd, args)
	case "reject":
		return c.reject(args)
	case "propose":
		return c.propose(args)
	case "runs":
		return c.runs(args)
	case "run":
		return c.run(args)
	case "pack":
		return c.pack(args)
	case "sync":
		res, err := c.m.Sync()
		if err != nil {
			return err
		}
		return c.print(res, func() {
			fmt.Fprintf(c.out, "checked %d run(s), finished %d\n", res.Checked, len(res.Finished))
			for _, e := range res.Errors {
				fmt.Fprintln(c.out, "  "+e)
			}
		})
	case "tick":
		res, err := c.m.Tick()
		if err != nil {
			return err
		}
		return c.print(res, func() {
			if res.Started > 0 {
				fmt.Fprintf(c.out, "started run %d\n", res.Started)
			} else {
				fmt.Fprintln(c.out, res.Why)
			}
		})
	case "status":
		return c.status()
	}
	return fail(exitUsage, "unknown command %q (see help)", cmd)
}

func (c *cli) printJSON(v any) error {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	fmt.Fprintln(c.out, string(b))
	return nil
}

func (c *cli) print(v any, text func()) error {
	if c.json {
		return c.printJSON(v)
	}
	text()
	return nil
}

func (c *cli) table(head string, rows [][]string) {
	w := tabwriter.NewWriter(c.out, 0, 0, 2, ' ', 0)
	fmt.Fprintln(w, head)
	for _, r := range rows {
		fmt.Fprintln(w, strings.Join(r, "\t"))
	}
	w.Flush()
}

// flags reads --name VALUE pairs (repeatable ones collect) and positionals.
func flags(args []string, withValue, repeat []string) (map[string]string, map[string][]string, []string, error) {
	one, many, pos := map[string]string{}, map[string][]string{}, []string{}
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case slices.Contains(withValue, a) || slices.Contains(repeat, a):
			if i+1 >= len(args) {
				return nil, nil, nil, fail(exitUsage, "%s needs a value", a)
			}
			i++
			if slices.Contains(repeat, a) {
				many[a] = append(many[a], args[i])
			} else {
				if _, dup := one[a]; dup {
					return nil, nil, nil, fail(exitUsage, "%s given twice", a)
				}
				one[a] = args[i]
			}
		case a == "--":
			pos = append(pos, args[i+1:]...)
			return one, many, pos, nil
		case strings.HasPrefix(a, "--"):
			return nil, nil, nil, fail(exitUsage, "unknown flag %s", a)
		default:
			pos = append(pos, a)
		}
	}
	return one, many, pos, nil
}

func intFlag(f map[string]string, name string, def, lo, hi int) (int, error) {
	v, ok := f[name]
	if !ok {
		return def, nil
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < lo || n > hi {
		return 0, fail(exitUsage, "%s must be a whole number %d–%d", name, lo, hi)
	}
	return n, nil
}

func oneID(cmd string, pos []string) (int64, error) {
	if len(pos) != 1 {
		return 0, fail(exitUsage, "%s takes one id", cmd)
	}
	id, err := strconv.ParseInt(pos[0], 10, 64)
	if err != nil || id < 1 {
		return 0, fail(exitUsage, "%q is not an id", pos[0])
	}
	return id, nil
}

// lazySync reads finished answers before a view, when a bus is there; a
// failure only warns, the view still shows the stored state.
func (c *cli) lazySync() {
	if !c.m.Bus.Has() {
		return
	}
	res, err := c.m.Sync()
	if err != nil {
		c.m.Logf("sync: %v", err)
		return
	}
	for _, e := range res.Errors {
		c.m.Logf("sync: %s", e)
	}
}

var fieldFlags = []string{"--title", "--summary", "--why", "--first-step", "--category", "--horizon", "--effort", "--impact", "--hint", "--tags", "--sources", "--project"}

func (c *cli) list(args []string) error {
	f, _, pos, err := flags(args, []string{"--status", "--category", "--grep", "--limit"}, nil)
	if err != nil {
		return err
	}
	if len(pos) > 0 {
		return fail(exitUsage, "list takes no positional arguments")
	}
	status := f["--status"]
	if status == "" {
		status = StatusNew
	}
	if status != "all" && !slices.Contains(Statuses, status) {
		return fail(exitUsage, "--status must be all or one of %s", strings.Join(Statuses, ", "))
	}
	limit, err := intFlag(f, "--limit", 200, 1, 100000)
	if err != nil {
		return err
	}
	c.lazySync()
	grep := strings.ToLower(f["--grep"])
	out := []*Proposal{}
	err = c.m.Store.View(func(d *storeDoc) error {
		for i := len(d.Proposals) - 1; i >= 0 && len(out) < limit; i-- {
			p := d.Proposals[i]
			if status != "all" && p.Status != status {
				continue
			}
			if cat := f["--category"]; cat != "" && p.Category != cat {
				continue
			}
			if grep != "" && !strings.Contains(strings.ToLower(p.Title+"\n"+p.Summary+"\n"+p.Why+"\n"+strings.Join(p.Tags, " ")), grep) {
				continue
			}
			out = append(out, p)
		}
		return nil
	})
	if err != nil {
		return err
	}
	return c.print(out, func() {
		if len(out) == 0 {
			fmt.Fprintf(c.out, "no %s proposals\n", status)
			return
		}
		rows := [][]string{}
		for _, p := range out {
			rows = append(rows, []string{strconv.FormatInt(p.ID, 10), p.Status, p.Category, dash(p.Effort), impact(p.Impact), p.ProposedBy, short(p.Title, 70)})
		}
		c.table("ID\tSTATUS\tCATEGORY\tEFFORT\tIMPACT\tBY\tTITLE", rows)
	})
}

func impact(n int) string {
	if n == 0 {
		return "-"
	}
	return strconv.Itoa(n)
}

func (c *cli) show(args []string) error {
	id, err := oneID("show", args)
	if err != nil {
		return err
	}
	c.lazySync()
	var doc struct {
		*Proposal
		History []*Entry `json:"history"`
	}
	err = c.m.Store.View(func(d *storeDoc) error {
		if doc.Proposal = d.find(id); doc.Proposal == nil {
			for _, t := range d.Tombstones {
				if t.ID == id {
					return fail(exitNotFound, "proposal %d was purged: %q (%s)", id, t.Title, dash(t.Reason))
				}
			}
			return fail(exitNotFound, "no proposal %d", id)
		}
		doc.History = []*Entry{}
		for _, e := range d.History {
			if e.Proposal == id {
				doc.History = append(doc.History, e)
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	p := doc.Proposal
	return c.print(doc, func() {
		fmt.Fprintf(c.out, "proposal %d — %s\n", p.ID, p.Title)
		line := func(k, v string) {
			if v != "" {
				fmt.Fprintf(c.out, "  %-11s %s\n", k, strings.ReplaceAll(v, "\n", "\n              "))
			}
		}
		line("status", p.Status)
		line("category", p.Category)
		line("horizon", p.Horizon)
		line("effort", p.Effort)
		if p.Impact > 0 {
			line("impact", strconv.Itoa(p.Impact))
		}
		line("hint", p.AgentHint)
		if p.Project != "" {
			line("project", homeShort(p.Project))
		}
		by := p.ProposedBy
		if p.Run > 0 {
			by += fmt.Sprintf(" (run %d)", p.Run)
		}
		line("by", by)
		line("summary", p.Summary)
		line("why", p.Why)
		line("first step", p.FirstStep)
		line("tags", strings.Join(p.Tags, ", "))
		line("sources", strings.Join(p.Sources, "; "))
		if p.DecidedBy != "" {
			line("decided", fmt.Sprintf("%s by %s at %s", p.Status, p.DecidedBy, p.DecidedAt))
		}
		line("reason", p.Reason)
		if o := p.Original; o != nil {
			line("original", fmt.Sprintf("%s [%s] — %s", o.Title, o.Category, short(o.Summary, 200)))
		}
		for _, cm := range p.Comments {
			line("comment", fmt.Sprintf("%s %s: %s", cm.At, cm.Actor, cm.Text))
		}
		for _, e := range doc.History {
			line("history", fmt.Sprintf("%s %s %s", e.At, e.Actor, e.Action))
		}
	})
}

// fields builds Fields or a Change from flags.
func fieldsFrom(f map[string]string, many map[string][]string) (Change, error) {
	var ch Change
	ptr := func(k string) *string {
		if v, ok := f[k]; ok {
			return &v
		}
		return nil
	}
	ch.Title, ch.Summary, ch.Why, ch.FirstStep = ptr("--title"), ptr("--summary"), ptr("--why"), ptr("--first-step")
	ch.Category, ch.Horizon, ch.Effort, ch.AgentHint = ptr("--category"), ptr("--horizon"), ptr("--effort"), ptr("--hint")
	if v, ok := f["--project"]; ok {
		if strings.HasPrefix(v, "~/") {
			home, err := os.UserHomeDir()
			if err != nil || home == "" {
				return ch, fail(exitUsage, "--project %q: no home directory to expand ~/ against", v)
			}
			v = filepath.Join(home, v[2:])
		}
		ch.Project = &v
	}
	if v, ok := f["--impact"]; ok {
		n, err := strconv.Atoi(v)
		if err != nil {
			return ch, fail(exitUsage, "--impact must be 1–5")
		}
		ch.Impact = &n
	}
	list := func(single, plural string) *[]string {
		vals, ok := many[single]
		if v, set := f[plural]; set {
			if v == "" {
				vals = []string{}
			} else {
				vals = append(vals, strings.Split(v, ",")...)
			}
			ok = true
		}
		if !ok {
			return nil
		}
		return &vals
	}
	ch.Tags, ch.Sources = list("--tag", "--tags"), list("--source", "--sources")
	return ch, nil
}

func (c *cli) add(args []string) error {
	f, many, pos, err := flags(args, fieldFlags, []string{"--tag", "--source"})
	if err != nil {
		return err
	}
	if len(pos) == 1 {
		if _, ok := f["--title"]; ok {
			return fail(exitUsage, "give the title once")
		}
		f["--title"] = pos[0]
	} else if len(pos) > 1 {
		return fail(exitUsage, "add takes one TITLE (quote it)")
	}
	ch, err := fieldsFrom(f, many)
	if err != nil {
		return err
	}
	var fl Fields
	deref := func(p *string) string {
		if p == nil {
			return ""
		}
		return *p
	}
	fl.Title, fl.Summary, fl.Why, fl.FirstStep = deref(ch.Title), deref(ch.Summary), deref(ch.Why), deref(ch.FirstStep)
	fl.Category, fl.Horizon, fl.Effort, fl.AgentHint = deref(ch.Category), deref(ch.Horizon), deref(ch.Effort), deref(ch.AgentHint)
	fl.Project = deref(ch.Project)
	if ch.Impact != nil {
		fl.Impact = *ch.Impact
	}
	if ch.Tags != nil {
		fl.Tags = *ch.Tags
	}
	if ch.Sources != nil {
		fl.Sources = *ch.Sources
	}
	if fl.Category == "" {
		return fail(exitUsage, "add needs --category (one of %s)", strings.Join(c.m.Cfg.CategoryNames(), ", "))
	}
	p, err := c.m.Add(fl)
	if err != nil {
		return err
	}
	return c.print(p, func() { fmt.Fprintf(c.out, "proposal %d (new, %s): %s\n", p.ID, p.Category, p.Title) })
}

func (c *cli) edit(args []string) error {
	f, many, pos, err := flags(args, fieldFlags, []string{"--tag", "--source"})
	if err != nil {
		return err
	}
	id, err := oneID("edit", pos)
	if err != nil {
		return err
	}
	ch, err := fieldsFrom(f, many)
	if err != nil {
		return err
	}
	p, diff, err := c.m.Edit(id, ch)
	if err != nil {
		return err
	}
	keys := make([]string, 0, len(diff))
	for k := range diff {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return c.print(map[string]any{"proposal": p, "changes": diff}, func() {
		fmt.Fprintf(c.out, "proposal %d edited: %s\n", p.ID, strings.Join(keys, ", "))
	})
}

func (c *cli) comment(args []string) error {
	_, _, pos, err := flags(args, nil, nil)
	if err != nil {
		return err
	}
	if len(pos) != 2 {
		return fail(exitUsage, "comment takes ID TEXT (TEXT - reads stdin)")
	}
	id, err := oneID("comment", pos[:1])
	if err != nil {
		return err
	}
	body := pos[1]
	if body == "-" {
		b, err := io.ReadAll(io.LimitReader(c.stdin, 64<<10))
		if err != nil {
			return err
		}
		body = string(b)
	}
	p, err := c.m.Comment(id, body)
	if err != nil {
		return err
	}
	return c.print(p, func() { fmt.Fprintf(c.out, "proposal %d: comment added (%d)\n", p.ID, len(p.Comments)) })
}

func (c *cli) verdict(cmd string, args []string) error {
	id, err := oneID(cmd, args)
	if err != nil {
		return err
	}
	if cmd == "purge" {
		t, err := c.m.Purge(id)
		if err != nil {
			return err
		}
		return c.print(t, func() { fmt.Fprintf(c.out, "proposal %d purged; its title and reason stay for the proposer\n", id) })
	}
	call := map[string]func(int64) (*Proposal, error){"approve": c.m.Approve, "reopen": c.m.Reopen}[cmd]
	p, err := call(id)
	if err != nil {
		return err
	}
	return c.print(p, func() { fmt.Fprintf(c.out, "proposal %d %s: %s\n", p.ID, p.Status, p.Title) })
}

func (c *cli) reject(args []string) error {
	f, _, pos, err := flags(args, []string{"--reason"}, nil)
	if err != nil {
		return err
	}
	id, err := oneID("reject", pos)
	if err != nil {
		return err
	}
	p, err := c.m.Reject(id, f["--reason"])
	if err != nil {
		return err
	}
	return c.print(p, func() { fmt.Fprintf(c.out, "proposal %d rejected: %s\n", p.ID, p.Title) })
}

func (c *cli) proposeOpts(args []string, withAgent bool) (ProposeOpts, error) {
	names := []string{"--count", "--focus"}
	if withAgent {
		names = append(names, "--agent")
	}
	f, _, pos, err := flags(args, names, nil)
	if err != nil {
		return ProposeOpts{}, err
	}
	if len(pos) > 0 {
		return ProposeOpts{}, fail(exitUsage, "unexpected %q", pos[0])
	}
	n, err := intFlag(f, "--count", 0, 1, 20)
	if err != nil {
		return ProposeOpts{}, err
	}
	return ProposeOpts{Count: n, Focus: f["--focus"], Agent: f["--agent"]}, nil
}

func (c *cli) propose(args []string) error {
	o, err := c.proposeOpts(args, true)
	if err != nil {
		return err
	}
	r, err := c.m.Propose(o)
	if err != nil {
		return err
	}
	return c.print(r, func() {
		fmt.Fprintf(c.out, "run %d: %d proposal(s) from %s, job %d (%s), pack %d bytes\n", r.ID, r.Count, r.Agent, r.Job, r.JobState, r.PackBytes)
	})
}

func (c *cli) pack(args []string) error {
	if err := c.m.needHuman("pack"); err != nil {
		return err
	}
	o, err := c.proposeOpts(args, false)
	if err != nil {
		return err
	}
	if o.Count == 0 {
		o.Count = c.m.Cfg.Proposer.Count
	}
	focus, err := text("focus", o.Focus, maxFocus, false)
	if err != nil {
		return fail(exitUsage, "%v", err)
	}
	var fb section
	if err := c.m.Store.View(func(d *storeDoc) error { fb = c.m.feedback(d); return nil }); err != nil {
		return err
	}
	rng := c.m.rng()
	limit := c.m.Cfg.Pack.MaxBytes
	if c.m.Bus.Has() {
		if w := c.m.workerLimit(); w > 0 && w < limit {
			limit = w
		}
	}
	p := c.m.Build(fb, o.Count, focus, drawLenses(c.m.Cfg.LensesList, c.m.Cfg.Proposer.Lenses, rng), rng, limit)
	return c.print(map[string]any{"prompt": p.Prompt, "bytes": len(p.Prompt), "limit": limit, "manifest": p.Manifest, "lenses": p.Lenses, "projects": p.Projects}, func() {
		fmt.Fprint(c.out, p.Prompt)
	})
}

func (c *cli) runs(args []string) error {
	f, _, pos, err := flags(args, []string{"--limit"}, nil)
	if err != nil {
		return err
	}
	if len(pos) > 0 {
		return fail(exitUsage, "runs takes no positional arguments")
	}
	limit, err := intFlag(f, "--limit", 20, 1, 100000)
	if err != nil {
		return err
	}
	c.lazySync()
	out := []*Run{}
	err = c.m.Store.View(func(d *storeDoc) error {
		for i := len(d.Runs) - 1; i >= 0 && len(out) < limit; i-- {
			out = append(out, d.Runs[i])
		}
		return nil
	})
	if err != nil {
		return err
	}
	return c.print(out, func() {
		if len(out) == 0 {
			fmt.Fprintln(c.out, "no runs yet")
			return
		}
		rows := [][]string{}
		for _, r := range out {
			job := "-"
			if r.Job > 0 {
				job = fmt.Sprintf("%d %s", r.Job, r.JobState)
			}
			note := r.Error
			if r.Status == RunDone {
				note = fmt.Sprintf("kept %d, skipped %d", len(r.Kept), len(r.Skipped))
			}
			rows = append(rows, []string{strconv.FormatInt(r.ID, 10), r.Status, r.Agent, job, r.Created, short(note, 60)})
		}
		c.table("RUN\tSTATUS\tAGENT\tJOB\tSTARTED\tRESULT", rows)
	})
}

func (c *cli) run(args []string) error {
	id, err := oneID("run", args)
	if err != nil {
		return err
	}
	c.lazySync()
	var r *Run
	err = c.m.Store.View(func(d *storeDoc) error {
		if r = d.run(id); r == nil {
			return fail(exitNotFound, "no run %d", id)
		}
		return nil
	})
	if err != nil {
		return err
	}
	return c.print(r, func() {
		fmt.Fprintf(c.out, "run %d — %s, %d from %s, requested by %s at %s\n", r.ID, r.Status, r.Count, r.Agent, r.RequestedBy, r.Created)
		if r.Job > 0 {
			fmt.Fprintf(c.out, "  job %d (%s), pack %d bytes\n", r.Job, r.JobState, r.PackBytes)
		}
		if r.Focus != "" {
			fmt.Fprintf(c.out, "  focus: %s\n", r.Focus)
		}
		for _, l := range r.Lenses {
			fmt.Fprintf(c.out, "  lens: %s\n", l)
		}
		for _, s := range r.Manifest {
			fmt.Fprintf(c.out, "  read %-28s %6d bytes %4d items %s\n", s.Name, s.Bytes, s.Items, s.Note)
		}
		if len(r.Kept) > 0 {
			fmt.Fprintf(c.out, "  kept: %v\n", r.Kept)
		}
		for _, s := range r.Skipped {
			fmt.Fprintf(c.out, "  skipped %q: %s\n", s.Title, s.Reason)
		}
		if r.Error != "" {
			fmt.Fprintf(c.out, "  error: %s\n", r.Error)
		}
	})
}

func (c *cli) status() error {
	c.lazySync()
	doc := map[string]any{}
	err := c.m.Store.View(func(d *storeDoc) error {
		counts := map[string]int{}
		for _, s := range Statuses {
			counts[s] = 0
		}
		for _, p := range d.Proposals {
			counts[p.Status]++
		}
		doc["counts"] = counts
		doc["purged"] = len(d.Tombstones)
		doc["agent"] = c.m.Cfg.Proposer.Agent
		doc["every_hours"] = c.m.Cfg.Proposer.EveryHours
		doc["max_open"] = c.m.Cfg.Proposer.MaxOpen
		if a := d.activeRun(); a != nil {
			doc["active_run"] = a
		}
		if n := len(d.Runs); n > 0 {
			doc["last_run"] = d.Runs[n-1]
		}
		return nil
	})
	if err != nil {
		return err
	}
	return c.print(doc, func() {
		counts := doc["counts"].(map[string]int)
		fmt.Fprintf(c.out, "proposals: %d new, %d approved, %d rejected, %d taken, %d done, %d purged\n",
			counts[StatusNew], counts[StatusApproved], counts[StatusRejected], counts[StatusTaken], counts[StatusDone], doc["purged"])
		fmt.Fprintf(c.out, "proposer:  agent %s, every %d h (0 = by hand), at most %d waiting\n", c.m.Cfg.Proposer.Agent, c.m.Cfg.Proposer.EveryHours, c.m.Cfg.Proposer.MaxOpen)
		if a, ok := doc["active_run"].(*Run); ok {
			fmt.Fprintf(c.out, "active:    run %d %s (job %d %s)\n", a.ID, a.Status, a.Job, a.JobState)
		}
		if l, ok := doc["last_run"].(*Run); ok {
			fmt.Fprintf(c.out, "last run:  %d %s at %s\n", l.ID, l.Status, l.Created)
		}
	})
}
