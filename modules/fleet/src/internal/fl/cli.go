package fl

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

const help = `fleet — the agent registry: configured, discovered and module agents, probes and what they cost

  agents [--all]                 the registry: source, driver, tier, access, pool, whether it can run
  show NAME                      one agent with the exact command the worker runs
  scan [--write | --clear]       look for harnesses on PATH and local Ollama models; --write keeps them
  probe NAME                     queue the probe prompt for an agent through the worker
  probes [--limit N]             probe verdicts (pending, ready, answered, failed, cancelled)
  stats [--days N]               jobs, success rate and time per agent, from the worker's events
  meter                          jobs per pool in the last hour and day against meter.caps, cooldowns
  now                            who works now: running, queued and stamp-waiting jobs per agent
  config                         the merged config as JSON

  --json before the command prints JSON. probe, probes and now need the modules.call grant;
  stats and meter need events.read. Agents run only through the worker module.
  scan --write and --clear are for the actors of gates.scan_actors (the humans' interfaces).
  Exit codes: 0 ok, 1 internal, 2 usage, 3 not found, 4 conflict, 5 config, 7 forbidden.
`

type cli struct {
	f    *Fleet
	out  io.Writer
	json bool
}

func setup(stderr io.Writer) (*Fleet, error) {
	cfg, err := LoadConfig(os.Getenv("KOMBINAT_CONFIG"))
	if err != nil {
		return nil, err
	}
	raw := os.Getenv("KOMBINAT_ACTOR")
	actor := raw
	if actor == "" {
		actor = "local"
	}
	// The core runs a module in its own directory; the adapters sit beside src/.
	wd, err := os.Getwd()
	if err != nil {
		return nil, err
	}
	return &Fleet{Cfg: cfg, Data: os.Getenv("KOMBINAT_DATA"), Dir: filepath.Join(wd, "adapters"), Bus: NewBus(), Actor: actor, rawActor: raw,
		Logf: func(f string, a ...any) { fmt.Fprintf(stderr, "fleet: "+f+"\n", a...) }}, nil
}

// Main is the cli entrypoint.
func Main(args []string, stdout, stderr io.Writer) int {
	c := &cli{out: stdout}
	if len(args) > 0 && args[0] == "--json" {
		c.json, args = true, args[1:]
	}
	if len(args) == 0 || args[0] == "help" || args[0] == "--help" || args[0] == "-h" {
		fmt.Fprint(stdout, help)
		return exitOK
	}
	f, err := setup(stderr)
	if err == nil {
		c.f = f
		err = c.dispatch(args[0], args[1:])
	}
	if err == nil {
		return exitOK
	}
	fmt.Fprintln(stderr, "fleet:", err)
	return exitCode(err)
}

func (c *cli) dispatch(cmd string, args []string) error {
	switch cmd {
	case "agents":
		return c.agents(args)
	case "show":
		return c.show(args)
	case "scan":
		return c.scan(args)
	case "probe":
		return c.probe(args)
	case "probes":
		return c.probes(args)
	case "stats":
		return c.stats(args)
	case "meter":
		return c.meter(args)
	case "now":
		return c.now(args)
	case "config":
		if len(args) > 0 {
			return fail(exitUsage, "config takes no arguments")
		}
		b, err := json.MarshalIndent(c.f.Cfg, "", "  ")
		if err != nil {
			return err
		}
		fmt.Fprintln(c.out, string(b))
		return nil
	}
	return fail(exitUsage, "unknown command %q (see help)", cmd)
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

func (c *cli) table(head string, rows [][]string) {
	tw := tabwriter.NewWriter(c.out, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, head)
	for _, r := range rows {
		fmt.Fprintln(tw, strings.Join(r, "\t"))
	}
	tw.Flush()
}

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

func intFlag(f map[string]string, name string, def, lo, hi int) (int, error) {
	s, ok := f[name]
	if !ok {
		return def, nil
	}
	n, err := strconv.Atoi(s)
	if err != nil || n < lo || n > hi {
		return 0, fail(exitUsage, "%s must be %d-%d", name, lo, hi)
	}
	return n, nil
}

func yes(b bool) string {
	if b {
		return "yes"
	}
	return "no"
}

func dash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

func (c *cli) agents(args []string) error {
	f, pos, err := flags(args, nil, []string{"--all"})
	if err != nil {
		return err
	}
	if len(pos) > 0 {
		return fail(exitUsage, "agents takes only --all")
	}
	all, warns, err := c.f.Registry()
	if err != nil {
		return err
	}
	shown := []Agent{}
	for _, a := range all {
		if a.Found || f["--all"] != "" {
			shown = append(shown, a)
		}
	}
	for _, w := range warns {
		c.f.Logf("%s", w)
	}
	doc := map[string]any{"agents": shown, "warnings": append([]string{}, warns...)}
	if !c.json {
		rows := [][]string{}
		for _, a := range shown {
			rows = append(rows, []string{a.Name, a.Source, dash(a.Driver), a.Tier, a.Access, a.Pool, dash(a.Model), yes(a.Found)})
		}
		if len(rows) == 0 {
			fmt.Fprintln(c.out, "no agent can run here (agents --all lists the missing ones)")
			return nil
		}
		c.table("NAME\tSOURCE\tDRIVER\tTIER\tACCESS\tPOOL\tMODEL\tFOUND", rows)
		if hidden := len(all) - len(shown); hidden > 0 {
			fmt.Fprintf(c.out, "%d more cannot run here: agents --all\n", hidden)
		}
		return nil
	}
	return c.print(doc, nil)
}

func (c *cli) show(args []string) error {
	if len(args) != 1 {
		return fail(exitUsage, "show takes one agent name")
	}
	a, err := c.f.Find(args[0])
	if err != nil {
		return err
	}
	return c.print(a, func() {
		line := func(k, v string) { fmt.Fprintf(c.out, "%-16s %s\n", k+":", v) }
		line("name", a.Name)
		line("description", dash(a.Description))
		line("source", a.Source)
		line("kind", a.Kind)
		line("driver", dash(a.Driver))
		line("model", dash(a.Model))
		line("effort", dash(a.Effort))
		line("models", dash(strings.Join(a.Models, " ")))
		line("efforts", dash(strings.Join(a.Efforts, " ")))
		line("access", a.Access)
		line("tier", a.Tier)
		line("pool", a.Pool)
		line("timeout", fmt.Sprintf("%d s (0 = the worker's run.timeout_seconds)", a.TimeoutSeconds))
		line("pass_env", dash(strings.Join(a.PassEnv, " ")))
		q := make([]string, len(a.Command))
		for i, s := range a.Command {
			q[i] = strconv.Quote(s)
		}
		line("command", strings.Join(q, " "))
		if a.Found {
			line("found", "yes")
		} else {
			line("found", "no: "+a.Missing)
		}
	})
}

func (c *cli) scan(args []string) error {
	f, pos, err := flags(args, nil, []string{"--write", "--clear"})
	if err != nil {
		return err
	}
	if len(pos) > 0 || (f["--write"] != "" && f["--clear"] != "") {
		return fail(exitUsage, "scan takes --write or --clear")
	}
	// Keeping a scan adds or removes runnable agents: only the humans' interfaces may.
	if a := c.f.rawActor; (f["--write"] != "" || f["--clear"] != "") && a != "" && !slices.Contains(c.f.Cfg.Gates.ScanActors, a) {
		return fail(exitDenied, "only %s may keep or clear a scan; this run is by %s", strings.Join(c.f.Cfg.Gates.ScanActors, ", "), a)
	}
	if f["--clear"] != "" {
		if err := c.f.WriteScan(nil); err != nil {
			return err
		}
		if err := c.f.Bus.Emit("scanned", "fleet/discovered", "discovered agents cleared",
			map[string]any{"written": true, "agents": []string{}, "count": 0}); err != nil {
			c.f.Logf("event fleet.scanned: %v", err)
		}
		return c.print(map[string]any{"cleared": true}, func() { fmt.Fprintln(c.out, "discovered agents cleared") })
	}
	found, warns := c.f.Scan()
	for _, w := range warns {
		c.f.Logf("%s", w)
	}
	write := f["--write"] != ""
	if write {
		if err := c.f.WriteScan(found); err != nil {
			return err
		}
		names := []string{}
		for _, x := range found {
			names = append(names, x.Name)
		}
		if err := c.f.Bus.Emit("scanned", "fleet/discovered", fmt.Sprintf("%d agents discovered and kept", len(found)),
			map[string]any{"written": true, "agents": names, "count": len(names)}); err != nil {
			c.f.Logf("event fleet.scanned: %v", err)
		}
	}
	doc := map[string]any{"found": found, "written": write, "warnings": append([]string{}, warns...)}
	return c.print(doc, func() {
		if len(found) == 0 {
			fmt.Fprintln(c.out, "nothing found")
			return
		}
		rows := [][]string{}
		for _, x := range found {
			rows = append(rows, []string{x.Name, x.Driver, x.Tier, x.Access, dash(x.Model), x.Via})
		}
		c.table("NAME\tDRIVER\tTIER\tACCESS\tMODEL\tVIA", rows)
		if write {
			fmt.Fprintf(c.out, "kept %d discovered agents; config agents of the same name win\n", len(found))
		} else {
			fmt.Fprintln(c.out, "nothing kept: scan --write registers them")
		}
	})
}

func (c *cli) probe(args []string) error {
	if len(args) != 1 {
		return fail(exitUsage, "probe takes one agent name")
	}
	p, err := c.f.StartProbe(args[0])
	if err != nil {
		return err
	}
	return c.print(p, func() {
		fmt.Fprintf(c.out, "probe %d of %s: worker job %d; probes shows the verdict\n", p.ID, p.Agent, p.Job)
	})
}

func (c *cli) probes(args []string) error {
	f, pos, err := flags(args, []string{"--limit"}, nil)
	if err != nil {
		return err
	}
	if len(pos) > 0 {
		return fail(exitUsage, "probes takes only --limit")
	}
	limit, err := intFlag(f, "--limit", 20, 1, 10000)
	if err != nil {
		return err
	}
	ps, err := c.f.Probes(limit)
	if err != nil {
		return err
	}
	return c.print(ps, func() {
		if len(ps) == 0 {
			fmt.Fprintln(c.out, "no probes yet: probe NAME")
			return
		}
		rows := [][]string{}
		for _, p := range ps {
			rows = append(rows, []string{strconv.FormatInt(p.ID, 10), p.Agent, strconv.FormatInt(p.Job, 10), p.Verdict,
				p.At.Local().Format("2006-01-02 15:04"), dash(p.Error)})
		}
		c.table("ID\tAGENT\tJOB\tVERDICT\tAT\tNOTE", rows)
	})
}

func (c *cli) stats(args []string) error {
	f, pos, err := flags(args, []string{"--days"}, nil)
	if err != nil {
		return err
	}
	if len(pos) > 0 {
		return fail(exitUsage, "stats takes only --days")
	}
	days, err := intFlag(f, "--days", c.f.Cfg.Stats.Days, 1, 365)
	if err != nil {
		return err
	}
	doc, err := c.f.Stats(days)
	if err != nil {
		return err
	}
	return c.print(doc, func() {
		rows := [][]string{}
		for _, s := range doc.Agents {
			succ := "-"
			if s.Success != nil {
				succ = fmt.Sprintf("%.0f%%", *s.Success*100)
			}
			last := "-"
			if !s.LastAt.IsZero() {
				last = s.LastState + " " + s.LastAt.Local().Format("01-02 15:04")
			}
			rows = append(rows, []string{s.Agent, strconv.Itoa(s.Enqueued), strconv.Itoa(s.Done), strconv.Itoa(s.Failed),
				succ, fmt.Sprintf("%.1f s", float64(s.AvgWallMS)/1000), last, dash(s.LastProbe)})
		}
		c.table("AGENT\tQUEUED\tDONE\tFAILED\tSUCCESS\tAVG\tLAST\tPROBE", rows)
		note := ""
		if doc.Truncated {
			note = fmt.Sprintf("; only the newest %d (stats.max_events)", doc.Events)
		}
		fmt.Fprintf(c.out, "%d worker events since %s%s\n", doc.Events, doc.Since.Local().Format("2006-01-02 15:04"), note)
	})
}

func (c *cli) meter(args []string) error {
	if len(args) > 0 {
		return fail(exitUsage, "meter takes no arguments")
	}
	pools, cut, err := c.f.Meter()
	if err != nil {
		return err
	}
	doc := map[string]any{"at": time.Now().UTC(), "pools": pools, "truncated": cut}
	return c.print(doc, func() {
		rows := [][]string{}
		for _, p := range pools {
			capOf := func(used, max int) string {
				if max == 0 {
					return strconv.Itoa(used)
				}
				return fmt.Sprintf("%d/%d", used, max)
			}
			rows = append(rows, []string{p.Pool, p.State, capOf(p.Hour, p.PerHour), capOf(p.Day, p.PerDay),
				dash(strings.Join(p.Agents, " ")), dash(p.Why)})
		}
		c.table("POOL\tSTATE\tHOUR\tDAY\tAGENTS\tWHY", rows)
		if cut {
			fmt.Fprintln(c.out, "only the newest stats.max_events worker events were read")
		}
	})
}

func (c *cli) now(args []string) error {
	if len(args) > 0 {
		return fail(exitUsage, "now takes no arguments")
	}
	busy, err := c.f.Now()
	if err != nil {
		return err
	}
	return c.print(busy, func() {
		if len(busy) == 0 {
			fmt.Fprintln(c.out, "nobody works now")
			return
		}
		rows := [][]string{}
		for _, b := range busy {
			ids := []string{}
			for _, id := range b.Running {
				ids = append(ids, strconv.FormatInt(id, 10))
			}
			since := "-"
			if b.Since != nil {
				since = time.Since(*b.Since).Round(time.Second).String()
			}
			rows = append(rows, []string{b.Agent, dash(strings.Join(ids, " ")), strconv.Itoa(b.Queued), strconv.Itoa(b.WaitingStamp), since})
		}
		c.table("AGENT\tRUNNING\tQUEUED\tSTAMP\tFOR", rows)
	})
}
