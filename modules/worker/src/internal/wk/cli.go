package wk

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"sort"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"
)

const (
	exitOK       = 0
	exitInternal = 1
	exitUsage    = 2
	exitNotFound = 3
	exitConflict = 4
	exitConfig   = 5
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
	var me *moduleError
	if errors.As(err, &me) {
		switch me.Code {
		case "not_found":
			return exitNotFound
		case "conflict":
			return exitConflict
		case "invalid":
			return exitUsage
		}
	}
	return exitInternal
}

const help = `worker — claims queued agent jobs and runs them within limits; answers are data, never run

  agents                                       the worker's own agents (used when the fleet cannot answer)
  enqueue AGENT (--prompt TEXT | --stdin | --task ID) [--title TEXT] [--priority N]
          [--model M] [--effort E] [--dir PATH]
                                               queue a job for an agent of the fleet registry; a gated
                                               tier asks approvals first; --model/--effort pick from the
                                               agent's allow-lists; --dir runs a full-access agent there
                                               (humans only, inside workdir.roots, always approved first)
  list [--state STATE] [--limit N]             jobs, newest first
  show ID                                      one job with its prompt
  output ID                                    the stored answer, as text
  cancel ID [--reason TEXT]                    drop a waiting job, or stop a running one
  status                                       live workers, counts and why queued jobs wait
  run --once                                   run what can start now, wait for it, then exit
  config                                       the merged config as JSON

  --json before the command prints JSON. The supervised loop (grant worker) runs under
  kombinat serve; --stdin reads the prompt through kombinat module run --stdin worker -- ...
  Exit codes: 0 ok, 1 internal, 2 usage, 3 not found, 4 conflict, 5 config.
`

type cli struct {
	w     *Worker
	out   io.Writer
	json  bool
	stdin io.Reader
}

func setup(stderr io.Writer) (*Worker, error) {
	cfg, err := LoadConfig(os.Getenv("KOMBINAT_CONFIG"))
	if err != nil {
		return nil, err
	}
	raw := os.Getenv("KOMBINAT_ACTOR")
	actor := raw
	if actor == "" {
		actor = "local"
	}
	return &Worker{Cfg: cfg, Store: Store{Dir: os.Getenv("KOMBINAT_DATA")}, Bus: NewBus(), Actor: actor, RawActor: raw,
		Name: fmt.Sprintf("w%d", os.Getpid()),
		Logf: func(f string, a ...any) { fmt.Fprintf(stderr, "worker: "+f+"\n", a...) }}, nil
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
	w, err := setup(stderr)
	if err == nil {
		c.w = w
		err = c.dispatch(args[0], args[1:])
	}
	if err == nil {
		return exitOK
	}
	fmt.Fprintln(stderr, "worker:", err)
	return exitCode(err)
}

// Daemon is the worker entrypoint: the loop the core supervises.
func Daemon(stdout, stderr io.Writer) int {
	w, err := setup(stderr)
	if err == nil {
		_, err = w.Loop(false, stdout)
	}
	if err != nil {
		fmt.Fprintln(stderr, "worker:", err)
		return exitCode(err)
	}
	fmt.Fprintln(stdout, "worker: stopped")
	return exitOK
}

func (c *cli) print(v any, text func()) error {
	if c.json {
		b, err := json.MarshalIndent(v, "", "  ")
		if err != nil {
			return err
		}
		fmt.Fprintln(c.out, string(b))
		return nil
	}
	text()
	return nil
}

func (c *cli) needData() error {
	if c.w.Store.Dir == "" {
		return fail(exitConfig, "KOMBINAT_DATA must name the module's data directory: run through kombinat")
	}
	return nil
}

func (c *cli) dispatch(cmd string, args []string) error {
	if cmd == "config" {
		return c.print(c.w.Cfg, func() {
			b, _ := json.Marshal(c.w.Cfg)
			fmt.Fprintln(c.out, string(b))
		})
	}
	if cmd == "agents" {
		return c.agents(args)
	}
	if err := c.needData(); err != nil {
		return err
	}
	switch cmd {
	case "enqueue":
		return c.enqueue(args)
	case "list":
		return c.list(args)
	case "show":
		return c.show(args)
	case "output":
		return c.output(args)
	case "cancel":
		return c.cancel(args)
	case "status":
		return c.status(args)
	case "run":
		if len(args) != 1 || args[0] != "--once" {
			return fail(exitUsage, "run takes --once; the endless loop is the worker entrypoint under kombinat serve")
		}
		n, err := c.w.Loop(true, io.Discard)
		if err != nil {
			return err
		}
		return c.print(map[string]any{"ran": n}, func() { fmt.Fprintf(c.out, "ran %d job(s)\n", n) })
	}
	return fail(exitUsage, "unknown command %q (see help)", cmd)
}

// flags reads --name VALUE pairs and bare --switches; positional arguments are returned.
func flags(args []string, withValue, switches []string) (map[string]string, []string, error) {
	got, pos := map[string]string{}, []string{}
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case slices.Contains(withValue, a):
			if i+1 >= len(args) {
				return nil, nil, fail(exitUsage, "%s needs a value", a)
			}
			got[a], i = args[i+1], i+1
		case slices.Contains(switches, a):
			got[a] = "1"
		case strings.HasPrefix(a, "--"):
			return nil, nil, fail(exitUsage, "unknown flag %s", a)
		default:
			pos = append(pos, a)
		}
	}
	return got, pos, nil
}

func parseID(s string) (int64, error) {
	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil || n < 1 {
		return 0, fail(exitUsage, "%q is not a job id", s)
	}
	return n, nil
}

func oneID(cmd string, pos []string) (int64, error) {
	if len(pos) != 1 {
		return 0, fail(exitUsage, "%s needs one job id", cmd)
	}
	return parseID(pos[0])
}

func (c *cli) agents(args []string) error {
	if len(args) > 0 {
		return fail(exitUsage, "agents takes no arguments")
	}
	type row struct {
		Name    string   `json:"name"`
		Adapter string   `json:"adapter"`
		Tier    string   `json:"tier"`
		Gated   bool     `json:"gated"`
		Timeout int      `json:"timeout_seconds"`
		Command []string `json:"command"`
		Found   bool     `json:"found"`
	}
	rows := []row{}
	names := []string{}
	for _, a := range c.w.Cfg.Agents {
		names = append(names, a.Name)
	}
	sort.Strings(names)
	for _, n := range names {
		a, _ := c.w.Cfg.Agent(n)
		_, err := lookPath(a.Command[0])
		rows = append(rows, row{n, a.Adapter, a.Tier, c.w.Cfg.Gated(a.Tier), a.TimeoutSeconds, a.Command, err == nil})
	}
	return c.print(rows, func() {
		if len(rows) == 0 {
			fmt.Fprintln(c.out, "no agents configured (add [[agents]] to config/worker.local.toml)")
			return
		}
		tw := tabwriter.NewWriter(c.out, 0, 4, 2, ' ', 0)
		fmt.Fprintln(tw, "NAME\tADAPTER\tTIER\tTIMEOUT\tPROGRAM")
		for _, r := range rows {
			tier, prog := r.Tier, r.Command[0]
			if r.Gated {
				tier += " (approval)"
			}
			if !r.Found {
				prog += " (not found)"
			}
			fmt.Fprintf(tw, "%s\t%s\t%s\t%ds\t%s\n", r.Name, r.Adapter, tier, r.Timeout, prog)
		}
		tw.Flush()
	})
}

func (c *cli) enqueue(args []string) error {
	f, pos, err := flags(args, []string{"--prompt", "--task", "--title", "--priority", "--model", "--effort", "--dir"}, []string{"--stdin"})
	if err != nil {
		return err
	}
	if len(pos) != 1 {
		return fail(exitUsage, "enqueue needs one agent name")
	}
	r := EnqueueRequest{Agent: pos[0], Prompt: f["--prompt"], Title: f["--title"], Model: f["--model"], Effort: f["--effort"], Dir: f["--dir"]}
	for _, k := range []string{"--model", "--effort", "--dir"} {
		if v, ok := f[k]; ok && v == "" {
			return fail(exitUsage, "%s needs a value", k)
		}
	}
	sources := 0
	for _, k := range []string{"--prompt", "--task", "--stdin"} {
		if _, ok := f[k]; ok {
			sources++
		}
	}
	if sources != 1 {
		return fail(exitUsage, "enqueue needs exactly one of --prompt, --stdin, --task")
	}
	if _, ok := f["--stdin"]; ok {
		b, err := io.ReadAll(io.LimitReader(c.stdin, int64(c.w.Cfg.Queue.PromptMaxBytes)+1))
		if err != nil {
			return err
		}
		r.Prompt = string(b)
	}
	if s, ok := f["--task"]; ok {
		if r.Task, err = parseID(s); err != nil {
			return err
		}
	}
	if s, ok := f["--priority"]; ok {
		if r.Priority, err = strconv.Atoi(s); err != nil {
			return fail(exitUsage, "--priority must be an integer")
		}
	}
	j, err := c.w.Enqueue(r)
	if err != nil {
		return err
	}
	return c.print(j, func() {
		fmt.Fprintf(c.out, "job %d (%s, %s): %s\n", j.ID, j.Agent, j.State, j.Title)
		if j.State == StatePending {
			fmt.Fprintf(c.out, "waiting for approval %d: kombinat module run approvals -- approve %d\n", j.Approval, j.Approval)
		}
	})
}

func (c *cli) list(args []string) error {
	f, pos, err := flags(args, []string{"--state", "--limit"}, nil)
	if err != nil {
		return err
	}
	if len(pos) > 0 {
		return fail(exitUsage, "list takes only --state and --limit")
	}
	state, limit := f["--state"], 50
	if state != "" && !slices.Contains(States, state) {
		return fail(exitUsage, "--state must be one of %s", strings.Join(States, ", "))
	}
	if s, ok := f["--limit"]; ok {
		if limit, err = strconv.Atoi(s); err != nil || limit < 1 || limit > 10000 {
			return fail(exitUsage, "--limit must be 1-10000")
		}
	}
	d, err := c.w.Store.Read()
	if err != nil {
		return err
	}
	jobs := []*Job{}
	for i := len(d.Jobs) - 1; i >= 0 && len(jobs) < limit; i-- {
		if state == "" || d.Jobs[i].State == state {
			jobs = append(jobs, d.Jobs[i])
		}
	}
	return c.print(jobs, func() {
		if len(jobs) == 0 {
			fmt.Fprintln(c.out, "no jobs")
			return
		}
		tw := tabwriter.NewWriter(c.out, 0, 4, 2, ' ', 0)
		fmt.Fprintln(tw, "ID\tSTATE\tAGENT\tTASK\tTITLE")
		for _, j := range jobs {
			task := "-"
			if j.Task != 0 {
				task = strconv.FormatInt(j.Task, 10)
			}
			fmt.Fprintf(tw, "%d\t%s\t%s\t%s\t%s\n", j.ID, j.State, j.Agent, task, cleanLine(j.Title, 60))
		}
		tw.Flush()
	})
}

func (c *cli) job(id int64) (*Job, error) {
	d, err := c.w.Store.Read()
	if err != nil {
		return nil, err
	}
	j := d.find(id)
	if j == nil {
		return nil, fail(exitNotFound, "no job %d", id)
	}
	return j, nil
}

func (c *cli) show(args []string) error {
	id, err := oneID("show", args)
	if err != nil {
		return err
	}
	j, err := c.job(id)
	if err != nil {
		return err
	}
	prompt, _ := os.ReadFile(c.w.Store.promptFile(id))
	doc := struct {
		*Job
		Prompt string `json:"prompt"`
	}{j, string(prompt)}
	return c.print(doc, func() {
		fmt.Fprintf(c.out, "job %d — %s\n", j.ID, j.Title)
		line := func(k, v string) {
			if v != "" {
				fmt.Fprintf(c.out, "  %-13s %s\n", k, v)
			}
		}
		line("state", j.State)
		line("agent", fmt.Sprintf("%s (adapter %s, tier %s)", j.Agent, j.Adapter, j.Tier))
		if len(j.Command) > 0 {
			cmd, _ := json.Marshal(j.Command)
			line("command", string(cmd))
			line("source", j.Source)
		}
		if j.Dir != "" {
			line("directory", j.Dir)
		}
		if j.Task != 0 {
			line("task", strconv.FormatInt(j.Task, 10))
		}
		if j.Approval != 0 {
			line("approval", strconv.FormatInt(j.Approval, 10))
		}
		line("requested by", j.RequestedBy)
		line("priority", strconv.Itoa(j.Priority))
		line("worker", j.Worker)
		line("created", j.Created)
		line("started", j.Started)
		line("finished", j.Finished)
		if j.ExitCode != nil {
			line("exit code", strconv.Itoa(*j.ExitCode))
		}
		if j.WallMS > 0 {
			line("took", (time.Duration(j.WallMS) * time.Millisecond).String())
		}
		if j.OutputSHA != "" {
			line("answer", fmt.Sprintf("%d bytes, sha256 %s (worker output %d)", j.OutputBytes, j.OutputSHA[:12], j.ID))
		}
		line("error", j.Error)
		if j.CancelBy != "" {
			line("cancelling", "asked by "+j.CancelBy)
		}
		for _, n := range j.Notes {
			line("note", n)
		}
		if j.StderrTail != "" {
			fmt.Fprintf(c.out, "\n--- stderr (tail) ---\n%s\n", j.StderrTail)
		}
		fmt.Fprintf(c.out, "\n--- prompt ---\n%s\n", prompt)
	})
}

func (c *cli) output(args []string) error {
	id, err := oneID("output", args)
	if err != nil {
		return err
	}
	j, err := c.job(id)
	if err != nil {
		return err
	}
	b, err := os.ReadFile(c.w.Store.outFile(id))
	if errors.Is(err, os.ErrNotExist) {
		return fail(exitNotFound, "job %d has no answer (%s)", id, j.State)
	}
	if err != nil {
		return err
	}
	return c.print(map[string]any{"job": id, "output": string(b), "truncated": j.Truncated}, func() {
		fmt.Fprintln(c.out, string(b))
	})
}

func (c *cli) cancel(args []string) error {
	f, pos, err := flags(args, []string{"--reason"}, nil)
	if err != nil {
		return err
	}
	id, err := oneID("cancel", pos)
	if err != nil {
		return err
	}
	j, now, err := c.w.Cancel(id, f["--reason"])
	if err != nil {
		return err
	}
	return c.print(j, func() {
		if now {
			fmt.Fprintf(c.out, "job %d cancelled\n", id)
		} else {
			fmt.Fprintf(c.out, "job %d: its worker %s stops it within a moment\n", id, j.Worker)
		}
	})
}

func (c *cli) status(args []string) error {
	if len(args) > 0 {
		return fail(exitUsage, "status takes no arguments")
	}
	d, err := c.w.Store.Read()
	if err != nil {
		return err
	}
	alive := c.w.Store.alive(time.Duration(c.w.Cfg.Run.AliveSeconds) * time.Second)
	workers := []string{}
	for n := range alive {
		workers = append(workers, n)
	}
	sort.Strings(workers)
	byState := map[string]int{}
	for _, s := range States {
		byState[s] = 0
	}
	for _, j := range d.Jobs {
		byState[j.State]++
	}
	type wait struct {
		ID     int64  `json:"id"`
		Agent  string `json:"agent"`
		Reason string `json:"reason"`
	}
	waits := []wait{}
	cnt := countRunning(d)
	for _, j := range queuedOrder(d) {
		reason := c.w.waitReason(j, cnt)
		if reason == "" {
			reason = "can start: no live worker claimed it yet"
			if len(workers) > 0 {
				reason = "can start: the next turn of a worker claims it"
			}
			cnt.total++
			cnt.agent[j.Agent]++
			cnt.adapter[j.Adapter]++
		}
		waits = append(waits, wait{j.ID, j.Agent, reason})
	}
	for _, j := range d.Jobs {
		if j.State == StatePending {
			waits = append(waits, wait{j.ID, j.Agent, fmt.Sprintf("waits for approval %d", j.Approval)})
		}
	}
	doc := map[string]any{"workers": workers, "jobs": byState, "waiting": waits, "work_dirs": c.w.workDirs()}
	return c.print(doc, func() {
		if len(workers) == 0 {
			fmt.Fprintln(c.out, "workers: none alive (the worker entrypoint runs under kombinat serve with the worker grant)")
		} else {
			fmt.Fprintf(c.out, "workers: %s\n", strings.Join(workers, ", "))
		}
		parts := []string{}
		for _, s := range States {
			parts = append(parts, fmt.Sprintf("%s %d", s, byState[s]))
		}
		fmt.Fprintf(c.out, "jobs: %s\n", strings.Join(parts, ", "))
		for _, w := range waits {
			fmt.Fprintf(c.out, "  job %d (%s): %s\n", w.ID, w.Agent, w.Reason)
		}
	})
}

func lookPath(prog string) (string, error) {
	if strings.Contains(prog, "/") {
		info, err := os.Stat(prog)
		if err != nil || info.IsDir() || info.Mode()&0o111 == 0 {
			return "", errors.New("not an executable")
		}
		return prog, nil
	}
	for _, dir := range strings.Split(os.Getenv("PATH"), ":") {
		if dir == "" {
			continue
		}
		p := dir + "/" + prog
		if info, err := os.Stat(p); err == nil && !info.IsDir() && info.Mode()&0o111 != 0 {
			return p, nil
		}
	}
	return "", errors.New("not found on PATH")
}
