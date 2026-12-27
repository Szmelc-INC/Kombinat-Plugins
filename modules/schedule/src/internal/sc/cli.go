package sc

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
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
	return exitInternal
}

const help = `schedule — when approved proposals go to an agent: spread over the day, under the pace

  list [--status S|open|all] [--limit N]   slots, newest first (default: open ones)
  show ID                       one slot with its history
  status                        the mode, why it sends or not now, the pace, counts, the next free slot
  plan                          give every approved proposal not yet on the schedule a slot (human only)
  replan                        lay every unpinned planned slot out again from now (human only)
  send ID                       send a planned or held slot now: the pace, the hours and plan mode
                                do not apply, mode off does (human only)
  edit ID [--at TIME] [--unpin] [--agent NAME|auto] [--note TEXT|""]   change an open slot (human
                                only); --at pins the slot, --unpin gives it the next free slot
  hold ID [--reason TEXT]       planned → held (human only)
  resume ID                     held → planned at the next free slot, or its pinned time (human only)
  cancel ID [--reason TEXT]     planned or held → cancelled, for good (human only)
  sync                          read the state of sent jobs from the worker
  tick                          sync, plan, and send the first due slot when the gate is open
                                (the core's schedule; the human may run it too)
  config                        the merged config as JSON

  TIME: 2026-11-21T14:30 or "2026-11-21 14:30" is local time; …Z or an offset (+01:00) is taken
  as written. --now TIME before the command sets the clock (human only: tests and dry runs).
  States: planned, held, sending, sent, done, failed, cancelled. Modes (config mode): off, plan, auto.
  --json before the command prints JSON. plan, replan, send, sync, tick and status need the
  module bus (grant modules.call).
  Exit codes: 0 ok, 1 internal, 2 usage, 3 not found, 4 conflict, 5 config, 7 forbidden.
`

// Module is one run of the cli with its config, state and caller.
type Module struct {
	Cfg   Config
	Store Store
	Bus   *Bus
	Actor string
	Human bool
	Logf  func(string, ...any)
}

type cli struct {
	m    *Module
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
		Logf: func(f string, a ...any) { fmt.Fprintf(stderr, "schedule: "+f+"\n", a...) }}
	m.Human = raw == "" || slices.Contains(cfg.Gates.HumanActors, raw)
	return m, nil
}

// ParseTime reads a time: without a zone it is local.
func ParseTime(s string) (time.Time, error) {
	s = strings.TrimSpace(s)
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t, nil
	}
	for _, f := range []string{"2006-01-02T15:04", "2006-01-02 15:04", "2006-01-02T15:04:05", "2006-01-02 15:04:05"} {
		if t, err := time.ParseInLocation(f, s, loc); err == nil {
			return t, nil
		}
	}
	return time.Time{}, fail(exitUsage, "%q is not a time: use 2026-11-21T14:30 (local), …Z or an offset", s)
}

// Main is the cli entrypoint.
func Main(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	c := &cli{out: stdout, now: time.Now()}
	var nowArg string
	for len(args) > 0 {
		if args[0] == "--json" {
			c.json, args = true, args[1:]
			continue
		}
		if args[0] == "--now" && len(args) > 1 {
			nowArg, args = args[1], args[2:]
			continue
		}
		break
	}
	if len(args) == 0 || args[0] == "help" || args[0] == "--help" || args[0] == "-h" {
		fmt.Fprint(stdout, help)
		return exitOK
	}
	m, err := setup(stderr)
	if err == nil && nowArg != "" {
		if !m.Human {
			err = fail(exitDenied, "--now is the human's (tests and dry runs); %s may not set the clock", m.Actor)
		} else {
			c.now, err = ParseTime(nowArg)
		}
	}
	if err == nil {
		c.m = m
		err = c.dispatch(args[0], args[1:])
	}
	if err == nil {
		return exitOK
	}
	fmt.Fprintln(stderr, "schedule:", err)
	return exitCode(err)
}

func (c *cli) human(cmd string) error {
	if !c.m.Human {
		return fail(exitDenied, "%s is the human's: %s may not (gates.human_actors)", cmd, c.m.Actor)
	}
	return nil
}

func (c *cli) dispatch(cmd string, args []string) error {
	switch cmd {
	case "config":
		return c.printJSON(c.m.Cfg)
	case "list":
		return c.list(args)
	case "show":
		return c.show(args)
	case "status":
		return c.status(args)
	case "sync":
		if len(args) > 0 {
			return fail(exitUsage, "sync takes no arguments")
		}
		res, err := c.m.Sync(c.now)
		if err != nil {
			return err
		}
		return c.print(res, func() {
			fmt.Fprintf(c.out, "checked %d sent slots, %d finished, %d reaped\n", res.Checked, len(res.Finished), len(res.Reaped))
			for _, e := range res.Errors {
				fmt.Fprintln(c.out, "error:", e)
			}
		})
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
			if res.Plan != nil && len(res.Plan.Planned)+len(res.Plan.Held)+len(res.Plan.Cancelled) > 0 {
				fmt.Fprintf(c.out, "planned %d, held %d, cancelled %d\n", len(res.Plan.Planned), len(res.Plan.Held), len(res.Plan.Cancelled))
			}
			switch {
			case res.Sent > 0:
				fmt.Fprintf(c.out, "sent slot %d\n", res.Sent)
			case len(res.Skipped) > 0:
				fmt.Fprintln(c.out, "not sent:", strings.Join(res.Skipped, "; "))
			default:
				fmt.Fprintln(c.out, "not sending:", res.Gate)
			}
		})
	case "plan":
		if err := c.noArgs(cmd, args); err != nil {
			return err
		}
		res, err := c.m.Plan(c.now)
		if err != nil {
			return err
		}
		return c.print(res, func() {
			fmt.Fprintf(c.out, "planned %d, held %d, cancelled %d, left for the human %d\n", len(res.Planned), len(res.Held), len(res.Cancelled), len(res.ForHuman))
			for _, n := range res.Notes {
				fmt.Fprintln(c.out, "note:", n)
			}
		})
	case "replan":
		if err := c.noArgs(cmd, args); err != nil {
			return err
		}
		moved, err := c.m.Replan(c.now)
		if err != nil {
			return err
		}
		return c.print(map[string]any{"moved": moved}, func() { fmt.Fprintf(c.out, "moved %d slots\n", len(moved)) })
	case "send", "resume":
		if err := c.human(cmd); err != nil {
			return err
		}
		id, err := oneID(cmd, args)
		if err != nil {
			return err
		}
		var s *Slot
		if cmd == "send" {
			s, err = c.m.Send(id, c.now, true)
		} else {
			s, err = c.m.Resume(id, c.now)
		}
		if err != nil {
			return err
		}
		return c.slotLine(s)
	case "hold", "cancel":
		if err := c.human(cmd); err != nil {
			return err
		}
		f, pos, err := flags(args, []string{"--reason"}, nil)
		if err != nil {
			return err
		}
		id, err := oneID(cmd, pos)
		if err != nil {
			return err
		}
		reason, err := text("--reason", f["--reason"], 500)
		if err != nil {
			return err
		}
		var s *Slot
		if cmd == "hold" {
			s, err = c.m.Hold(id, reason, c.now)
		} else {
			s, err = c.m.Cancel(id, reason, c.now)
		}
		if err != nil {
			return err
		}
		return c.slotLine(s)
	case "edit":
		return c.edit(args)
	}
	return fail(exitUsage, "unknown command %q (see help)", cmd)
}

func (c *cli) noArgs(cmd string, args []string) error {
	if err := c.human(cmd); err != nil {
		return err
	}
	if len(args) > 0 {
		return fail(exitUsage, "%s takes no arguments", cmd)
	}
	return nil
}

func (c *cli) edit(args []string) error {
	if err := c.human("edit"); err != nil {
		return err
	}
	f, pos, err := flags(args, []string{"--at", "--agent", "--note"}, []string{"--unpin"})
	if err != nil {
		return err
	}
	id, err := oneID("edit", pos)
	if err != nil {
		return err
	}
	var e Edit
	if v, ok := f["--at"]; ok {
		t, err := ParseTime(v)
		if err != nil {
			return err
		}
		e.At = &t
	}
	_, e.Unpin = f["--unpin"]
	if e.At != nil && e.Unpin {
		return fail(exitUsage, "--at pins and --unpin unpins: give one")
	}
	if v, ok := f["--agent"]; ok {
		if v == "auto" {
			v = ""
		} else if !nameRe.MatchString(v) {
			return fail(exitUsage, "--agent %q is not a kebab-case agent name (or auto)", v)
		}
		e.Agent = &v
	}
	if v, ok := f["--note"]; ok {
		v, err := text("--note", v, 1000)
		if err != nil {
			return err
		}
		e.Note = &v
	}
	if e.At == nil && !e.Unpin && e.Agent == nil && e.Note == nil {
		return fail(exitUsage, "edit needs --at, --unpin, --agent or --note")
	}
	s, err := c.m.Edit(id, e, c.now)
	if err != nil {
		return err
	}
	return c.slotLine(s)
}

// text checks free text: valid UTF-8, no control characters but newlines.
func text(name, v string, max int) (string, error) {
	v = strings.TrimSpace(v)
	if !utf8.ValidString(v) || len(v) > max || strings.IndexFunc(v, func(r rune) bool { return unicode.IsControl(r) && r != '\n' }) >= 0 {
		return "", fail(exitUsage, "%s must be valid text of at most %d bytes without control characters", name, max)
	}
	return v, nil
}

func localTime(s string) string {
	t, ok := parseStamp(s)
	if !ok {
		return "—"
	}
	return t.In(loc).Format("01-02 15:04")
}

func (c *cli) slotLine(s *Slot) error {
	return c.print(s, func() {
		pin := ""
		if s.Pinned {
			pin = ", pinned"
		}
		fmt.Fprintf(c.out, "slot %d (%s, %s%s): proposal %d %s\n", s.ID, s.Status, localTime(s.At), pin, s.Proposal, s.Title)
		if s.Reason != "" {
			fmt.Fprintln(c.out, "reason:", s.Reason)
		}
		if s.Job > 0 {
			fmt.Fprintf(c.out, "job %d at %s (%s)\n", s.Job, s.SentAgent, s.JobState)
		}
	})
}

func (c *cli) list(args []string) error {
	f, pos, err := flags(args, []string{"--status", "--limit"}, nil)
	if err != nil {
		return err
	}
	if len(pos) > 0 {
		return fail(exitUsage, "list takes no positional arguments")
	}
	status := f["--status"]
	if status == "" {
		status = "open"
	}
	if status != "open" && status != "all" && !slices.Contains(States, status) {
		return fail(exitUsage, "--status must be open, all or one of %s", strings.Join(States, ", "))
	}
	limit, err := intFlag(f, "--limit", 200, 1, 100000)
	if err != nil {
		return err
	}
	out := []*Slot{}
	err = c.m.Store.View(func(d *storeDoc) error {
		for i := len(d.Slots) - 1; i >= 0 && len(out) < limit; i-- {
			s := d.Slots[i]
			if status == "all" || s.Status == status || (status == "open" && Open(s.Status)) {
				out = append(out, s)
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	return c.print(out, func() {
		if len(out) == 0 {
			fmt.Fprintln(c.out, "no slots")
			return
		}
		rows := [][]string{}
		for _, s := range out {
			at := localTime(s.At)
			if s.Pinned {
				at += " ⚲"
			}
			job := "—"
			if s.Job > 0 {
				job = fmt.Sprintf("%d %s", s.Job, s.JobState)
			}
			rows = append(rows, []string{strconv.FormatInt(s.ID, 10), s.Status, at, strconv.FormatInt(s.Proposal, 10), job, short(s.Title, 60)})
		}
		c.table("ID\tSTATE\tAT\tPROPOSAL\tJOB\tTITLE", rows)
	})
}

func (c *cli) show(args []string) error {
	id, err := oneID("show", args)
	if err != nil {
		return err
	}
	var s *Slot
	err = c.m.Store.View(func(d *storeDoc) error {
		if s = d.find(id); s == nil {
			return fail(exitNotFound, "no slot %d", id)
		}
		return nil
	})
	if err != nil {
		return err
	}
	return c.print(s, func() {
		_ = c.slotLine(s)
		if s.Agent != "" {
			fmt.Fprintln(c.out, "agent:", s.Agent)
		}
		if s.Dir != "" {
			fmt.Fprintln(c.out, "directory:", s.Dir)
		}
		if s.Note != "" {
			fmt.Fprintln(c.out, "note:", s.Note)
		}
		for _, h := range s.History {
			fmt.Fprintf(c.out, "  %s  %s  %s  %s\n", localTime(h.At), h.Actor, h.Action, h.Note)
		}
	})
}

// Status is what the schedule shows on top.
type Status struct {
	At       string         `json:"at"`
	Mode     string         `json:"mode"`
	Gate     string         `json:"gate"`
	CanSend  bool           `json:"can_send"`
	InHours  bool           `json:"in_hours"`
	Pace     Pace           `json:"pace"`
	Hours    Hours          `json:"hours"`
	Agent    string         `json:"agent"`
	Counts   map[string]int `json:"counts"`
	Sends    Counts         `json:"sends"`
	NextDue  string         `json:"next_due,omitempty"`
	NextFree string         `json:"next_free"`
	Waiting  *int           `json:"waiting,omitempty"`
	ForHuman []int64        `json:"for_human,omitempty"`
	Notes    []string       `json:"notes,omitempty"`
}

func (c *cli) status(args []string) error {
	if len(args) > 0 {
		return fail(exitUsage, "status takes no arguments")
	}
	now, m := c.now, c.m
	st := Status{At: stamp(now), Mode: m.Cfg.Mode, Pace: m.Cfg.Pace, Hours: m.Cfg.Hours, Agent: m.Cfg.Send.Agent,
		InHours: InHours(now, m.Cfg.Hours), Counts: map[string]int{}}
	for _, s := range States {
		st.Counts[s] = 0
	}
	var seen []string
	err := m.Store.View(func(d *storeDoc) error {
		for _, s := range d.Slots {
			st.Counts[s.Status]++
			if s.Status == StPlanned && (st.NextDue == "" || s.At < st.NextDue) {
				st.NextDue = s.At
			}
		}
		st.Sends = count(d, now)
		st.NextFree = stamp(NextSlot(now, taken(d, now, 0, false), m.Cfg))
		seen = append(seen, d.Seen...)
		return nil
	})
	if err != nil {
		return err
	}
	st.Gate = Gate(m.Cfg, st.Sends, now)
	st.CanSend = st.Gate == ""
	if st.CanSend {
		st.Gate = "open: a due slot leaves on the next tick"
	}
	if m.Bus.Has() {
		if ps, _, err := m.approved(); err != nil {
			st.Notes = append(st.Notes, "proposals: "+err.Error())
		} else {
			w := 0
			for _, p := range ps {
				switch {
				case slices.Contains(seen, seenKey(p.ID, p.DecidedAt)):
				case slices.Contains(m.Cfg.Plan.SkipHints, p.AgentHint):
					st.ForHuman = append(st.ForHuman, p.ID)
				default:
					w++
				}
			}
			st.Waiting = &w
		}
	} else {
		st.Notes = append(st.Notes, "no module bus: approved proposals not counted")
	}
	return c.print(st, func() {
		fmt.Fprintf(c.out, "mode %s — %s\n", st.Mode, st.Gate)
		fmt.Fprintf(c.out, "hours %s–%s (now %s), pace %d/h, gap %s, %d/day, in flight ≤ %d, waiting for a stamp ≤ %d\n",
			st.Hours.From, st.Hours.To, map[bool]string{true: "inside", false: "outside"}[st.InHours], st.Pace.PerHour, Gap(st.Pace), st.Pace.PerDay, st.Pace.MaxInFlight, st.Pace.MaxWaitingStamp)
		parts := []string{}
		for _, s := range States {
			parts = append(parts, fmt.Sprintf("%s %d", s, st.Counts[s]))
		}
		fmt.Fprintln(c.out, "slots:", strings.Join(parts, ", "))
		fmt.Fprintf(c.out, "sends: %d in flight, %d waiting for a stamp, %d in the last hour\n", st.Sends.InFlight, st.Sends.WaitingStamp, st.Sends.LastHour)
		if st.NextDue != "" {
			fmt.Fprintln(c.out, "next due:", localTime(st.NextDue))
		}
		fmt.Fprintln(c.out, "next free slot:", localTime(st.NextFree))
		if st.Waiting != nil {
			fmt.Fprintf(c.out, "approved, not planned yet: %d; left for the human: %d\n", *st.Waiting, len(st.ForHuman))
		}
		for _, n := range st.Notes {
			fmt.Fprintln(c.out, "note:", n)
		}
	})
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
