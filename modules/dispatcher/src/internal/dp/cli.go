package dp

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
	"time"
	"unicode"
	"unicode/utf8"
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
	var nb *NobodyError
	if errors.As(err, &nb) {
		return exitConflict
	}
	return exitInternal
}

const maxPrompt = 1 << 20

const help = `dispatcher — who does the work: picks the agent for each job, part by part, and retries elsewhere

  enqueue AGENT (--stdin | --prompt TEXT) [--title T] [--model M] [--effort E] [--priority N]
          [--task ID] [--dir PATH] [NEED]   queue work like the worker's enqueue; AGENT auto (config
                                auto) = the dispatcher picks, any other name = that agent, never
                                another; --dir PATH (the human's, or gates.dir_actors) = work that
                                changes files runs there, at a full-access agent, after a stamp
  pick [NEED] [--dir PATH] [--agent NAME] [--exclude A,B] [--attempt N]
                                who would get the work now, every candidate's score or reason
  show ID                       one dispatch: reads its job, retries a failed one elsewhere, sends a
                                waiting one when an agent can take it
  list [--status S|open|all] [--limit N]   dispatches, newest first (default: open ones)
  cancel ID [--reason TEXT]     an open dispatch off for good, its job cancelled at the worker
                                (the human, or the caller that queued it)
  tick                          advance every open dispatch (the core's schedule; the human may too)
  config                        the merged config as JSON

  NEED: --hint H (code, research, write, ...), --category C, --size S|M|L|XL, or --role R
  [--needs none|read|full], and --complexity 1-5; without them config need.default_hint.
  States: waiting (no agent can take it now; shown to callers as queued), sent (its job's state),
  done, failed, cancelled. --json before the command prints JSON. enqueue, pick, tick and a
  following show need the module bus (grant modules.call).
  Exit codes: 0 ok, 1 internal, 2 usage, 3 not found, 4 conflict, 5 config, 7 forbidden.
`

type cli struct {
	m    *Module
	in   io.Reader
	out  io.Writer
	json bool
	now  time.Time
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
	m := &Module{Cfg: cfg, Store: Store{Dir: os.Getenv("KOMBINAT_DATA")}, Bus: NewBus(), Actor: actor,
		Logf: func(f string, a ...any) { fmt.Fprintf(stderr, "dispatcher: "+f+"\n", a...) }}
	m.Human = raw == "" || slices.Contains(cfg.Gates.HumanActors, raw)
	return m, nil
}

// Main is the cli entrypoint.
func Main(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	c := &cli{in: stdin, out: stdout, now: time.Now()}
	for len(args) > 0 && args[0] == "--json" {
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
	fmt.Fprintln(stderr, "dispatcher:", err)
	return exitCode(err)
}

func (c *cli) dispatch(cmd string, args []string) error {
	switch cmd {
	case "config":
		if len(args) > 0 {
			return fail(exitUsage, "config takes no arguments")
		}
		return c.printJSON(c.m.Cfg)
	case "enqueue":
		return c.enqueue(args)
	case "pick":
		return c.pick(args)
	case "show":
		id, err := oneID("show", args)
		if err != nil {
			return err
		}
		v, err := c.m.Show(id, c.now)
		if err != nil {
			return err
		}
		return c.print(v, func() { c.showText(v) })
	case "list":
		return c.list(args)
	case "cancel":
		f, pos, err := flags(args, []string{"--reason"}, nil)
		if err != nil {
			return err
		}
		id, err := oneID("cancel", pos)
		if err != nil {
			return err
		}
		reason, err := text("--reason", f["--reason"], 500)
		if err != nil {
			return err
		}
		v, err := c.m.Cancel(id, reason, c.now)
		if err != nil {
			return err
		}
		return c.print(v, func() { fmt.Fprintf(c.out, "dispatch %d cancelled\n", v.ID) })
	case "tick":
		if len(args) > 0 {
			return fail(exitUsage, "tick takes no arguments")
		}
		if !c.m.Human && !slices.Contains(c.m.Cfg.Gates.TickActors, c.m.Actor) {
			return fail(exitDenied, "tick is the human's or the core's schedule: %s may not (gates.tick_actors)", c.m.Actor)
		}
		res, err := c.m.Tick(c.now)
		if err != nil {
			return err
		}
		return c.print(res, func() {
			fmt.Fprintf(c.out, "checked %d open dispatches, %d changed\n", res.Checked, len(res.Changed))
			for _, e := range res.Events {
				fmt.Fprintln(c.out, e)
			}
		})
	}
	return fail(exitUsage, "unknown command %q (see help)", cmd)
}

var needFlags = []string{"--hint", "--category", "--size", "--role", "--needs", "--complexity"}

func (c *cli) need(f map[string]string, dir bool) (Need, error) {
	cx, err := intFlag(f, "--complexity", 0, 1, 5)
	if err != nil {
		return Need{}, err
	}
	return c.m.Cfg.NeedFor(NeedIn{Hint: f["--hint"], Category: f["--category"], Size: f["--size"], Role: f["--role"], Complexity: cx, Needs: f["--needs"], Dir: dir})
}

// checkDir takes a working directory only in a plain shape: an absolute, clean
// path of printable UTF-8. Where it may be (workdir.roots, never the Kombinat
// root) is the worker's to say, at enqueue and again at claim.
func checkDir(p string) error {
	switch {
	case p == "" || len(p) > 4096 || !utf8.ValidString(p):
		return fail(exitUsage, "--dir must be a path of at most 4096 bytes of UTF-8")
	case !filepath.IsAbs(p) || filepath.Clean(p) != p:
		return fail(exitUsage, "--dir %q must be an absolute, clean path", p)
	case strings.IndexFunc(p, unicode.IsControl) >= 0:
		return fail(exitUsage, "--dir must not hold control characters")
	}
	return nil
}

func (c *cli) enqueue(args []string) error {
	f, pos, err := flags(args, append([]string{"--prompt", "--title", "--model", "--effort", "--priority", "--task", "--dir"}, needFlags...), []string{"--stdin"})
	if err != nil {
		return err
	}
	if len(pos) != 1 {
		return fail(exitUsage, "enqueue takes one agent name (%s = the dispatcher picks)", c.m.Cfg.Auto)
	}
	if !nameRe.MatchString(pos[0]) {
		return fail(exitUsage, "%q is not an agent name", pos[0])
	}
	dir, hasDir := f["--dir"]
	if hasDir {
		if !c.m.Human && !slices.Contains(c.m.Cfg.Gates.DirActors, c.m.Actor) {
			return fail(exitDenied, "--dir is the human's or an actor's of gates.dir_actors: %s may not", c.m.Actor)
		}
		if err := checkDir(dir); err != nil {
			return err
		}
	}
	_, hasStdin := f["--stdin"]
	_, hasPrompt := f["--prompt"]
	if hasStdin == hasPrompt {
		return fail(exitUsage, "give the work as --stdin or --prompt TEXT, one of them")
	}
	prompt := f["--prompt"]
	if hasStdin {
		b, err := io.ReadAll(io.LimitReader(c.in, maxPrompt+1))
		if err != nil {
			return err
		}
		prompt = string(b)
	}
	if strings.TrimSpace(prompt) == "" || len(prompt) > maxPrompt || !utf8.ValidString(prompt) {
		return fail(exitUsage, "the work order must be non-empty UTF-8 of at most %d bytes", maxPrompt)
	}
	title := f["--title"]
	if title == "" {
		title = strings.TrimSpace(strings.SplitN(strings.TrimSpace(prompt), "\n", 2)[0])
		title = short(strings.Map(func(r rune) rune {
			if unicode.IsControl(r) {
				return ' '
			}
			return r
		}, title), 100)
	}
	if title, err = text("--title", title, 200); err != nil {
		return err
	}
	params := map[string]string{}
	for _, k := range []string{"model", "effort"} {
		if v := f["--"+k]; v != "" {
			if !valueRe.MatchString(v) {
				return fail(exitUsage, "--%s %q is not a plain value", k, v)
			}
			params[k] = v
		}
	}
	for _, k := range []string{"--priority", "--task"} {
		if v, ok := f[k]; ok {
			if _, err := strconv.ParseInt(v, 10, 64); err != nil {
				return fail(exitUsage, "%s must be a whole number", k)
			}
		}
	}
	n, err := c.need(f, hasDir)
	if err != nil {
		return err
	}
	v, err := c.m.Enqueue(Request{Agent: pos[0], Title: title, Prompt: prompt, Need: n, Params: params, Priority: f["--priority"], Task: f["--task"], Dir: dir}, c.now)
	if err != nil {
		return err
	}
	return c.print(v, func() {
		if v.Status == StSent {
			fmt.Fprintf(c.out, "dispatch %d → %s, job %d (%s)\n", v.ID, v.Agent, v.Job, v.State)
			fmt.Fprintln(c.out, v.last().Reason)
			return
		}
		fmt.Fprintf(c.out, "dispatch %d %s: %s\n", v.ID, v.Status, v.Reason)
	})
}

func (c *cli) pick(args []string) error {
	f, pos, err := flags(args, append([]string{"--agent", "--exclude", "--attempt", "--model", "--effort", "--dir"}, needFlags...), nil)
	if err != nil {
		return err
	}
	if len(pos) > 0 {
		return fail(exitUsage, "pick takes only flags")
	}
	_, hasDir := f["--dir"]
	if hasDir {
		if err := checkDir(f["--dir"]); err != nil {
			return err
		}
	}
	n, err := c.need(f, hasDir)
	if err != nil {
		return err
	}
	attempt, err := intFlag(f, "--attempt", 0, 0, 9)
	if err != nil {
		return err
	}
	o := PickOpts{Forced: f["--agent"], Attempt: attempt, Params: map[string]string{"model": f["--model"], "effort": f["--effort"]}}
	if f["--exclude"] != "" {
		o.Exclude = strings.Split(f["--exclude"], ",")
	}
	if n.Hold != "" {
		return fail(exitConflict, "%s", n.Hold)
	}
	snap, err := c.m.Snapshot()
	if err != nil {
		return err
	}
	p, perr := c.m.Cfg.Choose(snap, n, o)
	doc := map[string]any{"need": n, "pick": p, "notes": append([]string{}, snap.Notes...)}
	if perr != nil {
		doc["error"] = perr.Error()
	}
	if err := c.print(doc, func() {
		if perr == nil {
			fmt.Fprintln(c.out, p.Reason)
		}
		rows := [][]string{}
		for _, cd := range p.Candidates {
			what := cd.Why
			if cd.OK {
				keys := sortedKeys(cd.Parts)
				parts := make([]string, len(keys))
				for i, k := range keys {
					parts[i] = fmt.Sprintf("%s %+g", k, cd.Parts[k])
				}
				what = fmt.Sprintf("%g = %s", cd.Score, strings.Join(parts, ", "))
			}
			rows = append(rows, []string{cd.Entry, cd.Agent, cd.Pool, strconv.Itoa(cd.Tier), what})
		}
		c.table("ENTRY\tAGENT\tPOOL\tTIER\tSCORE OR WHY NOT", rows)
		for _, nt := range snap.Notes {
			fmt.Fprintln(c.out, "note:", nt)
		}
	}); err != nil {
		return err
	}
	if perr != nil {
		return fail(exitConflict, "%s", perr.Error())
	}
	return nil
}

func (c *cli) list(args []string) error {
	f, pos, err := flags(args, []string{"--status", "--limit"}, nil)
	if err != nil {
		return err
	}
	if len(pos) > 0 {
		return fail(exitUsage, "list takes only --status and --limit")
	}
	status := f["--status"]
	if status == "" {
		status = "open"
	}
	if status != "open" && status != "all" && !slices.Contains(States, status) {
		return fail(exitUsage, "--status must be open, all or one of %s", strings.Join(States, ", "))
	}
	limit, err := intFlag(f, "--limit", 100, 1, 100000)
	if err != nil {
		return err
	}
	out := []View{}
	err = c.m.Store.View(func(d *storeDoc) error {
		for i := len(d.Dispatches) - 1; i >= 0 && len(out) < limit; i-- {
			x := d.Dispatches[i]
			if status == "all" || x.Status == status || (status == "open" && Open(x.Status)) {
				out = append(out, ViewOf(x))
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	return c.print(out, func() {
		if len(out) == 0 {
			fmt.Fprintln(c.out, "no dispatches")
			return
		}
		rows := [][]string{}
		for _, v := range out {
			job := "-"
			if v.Job != 0 {
				job = strconv.FormatInt(v.Job, 10)
			}
			agent := v.Agent
			if agent == "" {
				agent = "-"
			}
			rows = append(rows, []string{strconv.FormatInt(v.ID, 10), v.Status, v.State, agent, job, strconv.Itoa(len(v.Attempts)), short(v.Title, 60)})
		}
		c.table("ID\tSTATUS\tSTATE\tAGENT\tJOB\tTRIES\tTITLE", rows)
	})
}

func (c *cli) showText(v View) {
	fmt.Fprintf(c.out, "dispatch %d — %s (%s)\n", v.ID, v.Title, v.Status)
	fmt.Fprintf(c.out, "need: role %s, complexity %d, needs %s", v.Need.Role, v.Need.Complexity, v.Need.Needs)
	if v.Forced != "" {
		fmt.Fprintf(c.out, ", agent %s chosen by the caller", v.Forced)
	}
	fmt.Fprintln(c.out)
	if v.Dir != "" {
		fmt.Fprintln(c.out, "directory:", v.Dir)
	}
	if v.Reason != "" {
		fmt.Fprintln(c.out, "reason:", v.Reason)
	}
	if v.NextTry != "" && v.Status == StWaiting {
		fmt.Fprintln(c.out, "next try:", v.NextTry)
	}
	for i, a := range v.Attempts {
		fmt.Fprintf(c.out, "attempt %d: %s (%s), job %d %s", i+1, a.Agent, a.Entry, a.Job, a.JobState)
		if a.Error != "" {
			fmt.Fprintf(c.out, ": %s", a.Error)
		}
		fmt.Fprintf(c.out, "\n  %s\n", a.Reason)
	}
	for _, s := range v.History {
		fmt.Fprintf(c.out, "  %s %s %s %s\n", s.At, s.Actor, s.Action, s.Note)
	}
}

func text(name, v string, max int) (string, error) {
	v = strings.TrimSpace(v)
	if !utf8.ValidString(v) || len(v) > max || strings.IndexFunc(v, unicode.IsControl) >= 0 {
		return "", fail(exitUsage, "%s must be one line of at most %d bytes", name, max)
	}
	return v, nil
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

// flags reads --name VALUE pairs and bare switches, and positionals.
func flags(args []string, withValue, switches []string) (map[string]string, []string, error) {
	one, pos := map[string]string{}, []string{}
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case slices.Contains(withValue, a):
			if i+1 >= len(args) {
				return nil, nil, fail(exitUsage, "%s needs a value", a)
			}
			i++
			if _, dup := one[a]; dup {
				return nil, nil, fail(exitUsage, "%s given twice", a)
			}
			one[a] = args[i]
		case slices.Contains(switches, a):
			one[a] = ""
		case a == "--":
			return one, append(pos, args[i+1:]...), nil
		case strings.HasPrefix(a, "--"):
			return nil, nil, fail(exitUsage, "unknown flag %s", a)
		default:
			pos = append(pos, a)
		}
	}
	return one, pos, nil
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
