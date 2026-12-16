// Live terminal: the event log by day with filters, one event with its full
// payload and neighbours, and a live verbose feed. It reads the log only
// through the module bus (KOMBINAT_BUS), so it needs the events.read grant
// (DECISIONS.md 34 and 35). Standard library only.
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"
)

// Exit codes: 0 ok, 2 usage, 3 not found, 5 config or no bus, 6 bus error.
const (
	exitOK       = 0
	exitUsage    = 2
	exitNotFound = 3
	exitConfig   = 5
	exitBus      = 6
)

type event struct {
	ID      int64          `json:"id"`
	TS      time.Time      `json:"ts"`
	Actor   string         `json:"actor"`
	Action  string         `json:"action"`
	Subject string         `json:"subject,omitempty"`
	Summary string         `json:"summary"`
	Payload map[string]any `json:"payload,omitempty"`
}

type config struct {
	View   struct{ Limit int }   `json:"view"`
	Show   struct{ Context int } `json:"show"`
	Follow struct {
		Seconds      int `json:"seconds"`
		PayloadBytes int `json:"payload_bytes"`
	} `json:"follow"`
}

type usageError struct{ msg string }

func (e usageError) Error() string { return e.msg }

type codedError struct {
	code int
	msg  string
}

func (e codedError) Error() string { return e.msg }

func main() { os.Exit(run(os.Args[1:], os.Stdout, os.Stderr)) }

func run(args []string, stdout, stderr io.Writer) int {
	asJSON := false
	if len(args) > 0 && args[0] == "--json" {
		asJSON, args = true, args[1:]
	}
	if len(args) == 0 || args[0] == "help" || args[0] == "--help" || args[0] == "-h" {
		fmt.Fprint(stdout, help)
		return exitOK
	}
	cfg, err := loadConfig()
	if err != nil {
		fmt.Fprintln(stderr, "live-terminal:", err)
		return exitConfig
	}
	out := &printer{w: stdout, json: asJSON, payloadBytes: cfg.Follow.PayloadBytes}
	switch args[0] {
	case "config":
		return printConfig(cfg, stdout)
	case "view":
		err = view(cfg, out, args[1:])
	case "show":
		err = show(cfg, out, args[1:])
	case "follow":
		err = follow(cfg, out, args[1:])
	default:
		err = usageError{fmt.Sprintf("unknown command %q (want view, show, follow or help)", args[0])}
	}
	var ue usageError
	var ce codedError
	switch {
	case err == nil:
		return exitOK
	case errors.As(err, &ue):
		fmt.Fprintln(stderr, "live-terminal:", err)
		return exitUsage
	case errors.As(err, &ce):
		fmt.Fprintln(stderr, "live-terminal:", err)
		return ce.code
	}
	fmt.Fprintln(stderr, "live-terminal:", err)
	return exitBus
}

const help = `live-terminal — the event log by day, one event in full, a live feed

  view   [filters] [--limit N] [--before ID] [--failures]   events grouped by day, oldest first
  show   ID                                                 one event, its whole payload, its neighbours
  follow [filters] [--after ID] [--seconds N] [--failures]  new events as they land, with payloads

  filters: --actor ACTOR  --action ACTION (or a dotted prefix)  --subject SUBJECT  --grep TEXT
  config                                                    the merged config as JSON
  --json before the command prints JSON (follow: one event per line).
  Reads through the module bus: needs the events.read grant (config/core.toml modules.grants).
`

// printConfig prints the merged config as config show would, for checks.
func printConfig(c config, w io.Writer) int {
	doc := map[string]any{"enabled": false,
		"view":   map[string]any{"limit": c.View.Limit},
		"show":   map[string]any{"context": c.Show.Context},
		"follow": map[string]any{"seconds": c.Follow.Seconds, "payload_bytes": c.Follow.PayloadBytes}}
	if raw := os.Getenv("KOMBINAT_CONFIG"); raw != "" {
		var in map[string]any
		if json.Unmarshal([]byte(raw), &in) == nil {
			doc["enabled"] = in["enabled"]
		}
	}
	b, _ := json.Marshal(doc)
	fmt.Fprintln(w, string(b))
	return exitOK
}

// loadConfig reads KOMBINAT_CONFIG over the defaults of config.default.toml.
func loadConfig() (config, error) {
	var c config
	c.View.Limit, c.Show.Context, c.Follow.Seconds, c.Follow.PayloadBytes = 200, 5, 20, 4000
	if raw := os.Getenv("KOMBINAT_CONFIG"); raw != "" {
		if err := json.Unmarshal([]byte(raw), &c); err != nil {
			return c, fmt.Errorf("KOMBINAT_CONFIG: %v", err)
		}
	}
	switch {
	case c.View.Limit < 1 || c.View.Limit > 1000:
		return c, errors.New("view.limit must be 1-1000")
	case c.Show.Context < 0 || c.Show.Context > 50:
		return c, errors.New("show.context must be 0-50")
	case c.Follow.Seconds < 1 || c.Follow.Seconds > 25:
		return c, errors.New("follow.seconds must be 1-25")
	case c.Follow.PayloadBytes < 0 || c.Follow.PayloadBytes > 65536:
		return c, errors.New("follow.payload_bytes must be 0-65536")
	}
	return c, nil
}

// filters are the flags every reading command shares.
type filters struct {
	actor, action, subject, grep string
	failures                     bool
}

func (f *filters) bind(fs *flag.FlagSet) {
	fs.StringVar(&f.actor, "actor", "", "")
	fs.StringVar(&f.action, "action", "", "")
	fs.StringVar(&f.subject, "subject", "", "")
	fs.StringVar(&f.grep, "grep", "", "")
	fs.BoolVar(&f.failures, "failures", false, "")
}

func (f filters) query() url.Values {
	q := url.Values{}
	for k, v := range map[string]string{"actor": f.actor, "action": f.action, "subject": f.subject, "q": f.grep} {
		if v != "" {
			q.Set(k, v)
		}
	}
	return q
}

func parse(name string, args []string, setup func(*flag.FlagSet)) ([]string, error) {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	setup(fs)
	if err := fs.Parse(args); err != nil {
		return nil, usageError{name + ": " + err.Error()}
	}
	return fs.Args(), nil
}

func view(cfg config, out *printer, args []string) error {
	var f filters
	limit, before := cfg.View.Limit, int64(0)
	rest, err := parse("view", args, func(fs *flag.FlagSet) {
		f.bind(fs)
		fs.IntVar(&limit, "limit", limit, "")
		fs.Int64Var(&before, "before", 0, "")
	})
	if err != nil {
		return err
	}
	if len(rest) > 0 || limit < 1 || limit > 1000 || before < 0 {
		return usageError{"view takes only flags; --limit is 1-1000"}
	}
	q := f.query()
	q.Set("limit", strconv.Itoa(limit))
	if before > 0 {
		q.Set("before", strconv.FormatInt(before, 10))
	}
	list, err := events(context.Background(), q)
	if err != nil {
		return err
	}
	list = keep(list, f.failures)
	if out.json {
		return out.doc(map[string]any{"days": byDay(list), "count": len(list)})
	}
	if len(list) == 0 {
		fmt.Fprintln(out.w, "no events match")
		return nil
	}
	for _, d := range byDay(list) {
		fmt.Fprintf(out.w, "== %s (%s) — %d %s\n", d.Day, d.Weekday, len(d.Events), plural(len(d.Events), "event", "events"))
		for _, e := range d.Events {
			out.line(e, false)
		}
	}
	if len(list) == limit {
		fmt.Fprintf(out.w, "-- older: view --before %d\n", list[0].ID)
	}
	return nil
}

func show(cfg config, out *printer, args []string) error {
	if len(args) != 1 {
		return usageError{"show takes one event id"}
	}
	id, err := strconv.ParseInt(strings.TrimPrefix(args[0], "#"), 10, 64)
	if err != nil || id < 1 {
		return usageError{"show: the id must be a positive number"}
	}
	ctx := context.Background()
	one, err := events(ctx, url.Values{"after": {strconv.FormatInt(id-1, 10)}, "limit": {"1"}})
	if err != nil {
		return err
	}
	if len(one) == 0 || one[0].ID != id {
		return codedError{exitNotFound, fmt.Sprintf("no event #%d", id)}
	}
	e := one[0]
	var before, after []event
	if n := cfg.Show.Context; n > 0 && e.Subject != "" {
		near := url.Values{"subject": {e.Subject}, "limit": {strconv.Itoa(n)}}
		near.Set("before", strconv.FormatInt(id, 10))
		if before, err = events(ctx, near); err != nil {
			return err
		}
		near.Del("before")
		near.Set("after", strconv.FormatInt(id, 10))
		if after, err = events(ctx, near); err != nil {
			return err
		}
	}
	if out.json {
		return out.doc(map[string]any{"event": e, "before": before, "after": after})
	}
	fmt.Fprintf(out.w, "#%d  %s\n", e.ID, e.TS.Local().Format("2006-01-02 15:04:05"))
	fmt.Fprintf(out.w, "actor    %s\naction   %s\nsubject  %s\nsummary  %s\n", clean(e.Actor), clean(e.Action), clean(e.Subject), clean(e.Summary))
	if failed(e) {
		fmt.Fprintln(out.w, "failure  yes")
	}
	if len(e.Payload) > 0 {
		b, _ := json.MarshalIndent(e.Payload, "", "  ")
		fmt.Fprintf(out.w, "payload\n%s\n", clean(string(b)))
	}
	if len(before)+len(after) > 0 {
		fmt.Fprintf(out.w, "-- same subject around it\n")
		for _, x := range before {
			out.line(x, false)
		}
		fmt.Fprintf(out.w, "   >> #%d\n", e.ID)
		for _, x := range after {
			out.line(x, false)
		}
	}
	return nil
}

func follow(cfg config, out *printer, args []string) error {
	var f filters
	seconds, after := cfg.Follow.Seconds, int64(-1)
	rest, err := parse("follow", args, func(fs *flag.FlagSet) {
		f.bind(fs)
		fs.IntVar(&seconds, "seconds", seconds, "")
		fs.Int64Var(&after, "after", -1, "")
	})
	if err != nil {
		return err
	}
	if len(rest) > 0 || seconds < 1 || seconds > 25 {
		return usageError{"follow takes only flags; --seconds is 1-25 (a run ends within the core's timeout)"}
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Duration(seconds)*time.Second)
	defer cancel()
	if after < 0 {
		last, err := events(ctx, url.Values{"limit": {"1"}})
		if err != nil {
			return err
		}
		after = 0
		if len(last) > 0 {
			after = last[0].ID
		}
	}
	if !out.json {
		fmt.Fprintf(out.w, "-- following after #%d for %ds\n", after, seconds)
	}
	for {
		left := time.Until(deadline(ctx))
		if left < time.Second {
			break
		}
		q := f.query()
		q.Set("after", strconv.FormatInt(after, 10))
		q.Set("limit", "1000")
		q.Set("wait", strconv.Itoa(int(min(left, 25*time.Second)/time.Second)))
		list, err := events(ctx, q)
		if ctx.Err() != nil {
			break
		}
		if err != nil {
			return err
		}
		for _, e := range list {
			after = max(after, e.ID)
			if f.failures && !failed(e) {
				continue
			}
			if out.json {
				b, _ := json.Marshal(e)
				fmt.Fprintln(out.w, string(b))
			} else {
				out.line(e, true)
			}
		}
	}
	if !out.json {
		fmt.Fprintf(out.w, "-- stopped at #%d; continue with follow --after %d\n", after, after)
	}
	return nil
}

func deadline(ctx context.Context) time.Time {
	d, _ := ctx.Deadline()
	return d
}

// events asks the bus; the core redacts secret-shaped keys before anything lands.
func events(ctx context.Context, q url.Values) ([]event, error) {
	path := os.Getenv("KOMBINAT_BUS")
	if path == "" {
		return nil, codedError{exitConfig, "no module bus: run through kombinat with the events.read grant (config/core.toml: modules.grants = [\"live-terminal:events.read\"])"}
	}
	c := &http.Client{Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", path)
	}}}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://bus/events?"+q.Encode(), nil)
	if err != nil {
		return nil, err
	}
	res, err := c.Do(req)
	if err != nil {
		return nil, fmt.Errorf("module bus: %w", err)
	}
	defer res.Body.Close()
	var doc struct {
		OK    bool    `json:"ok"`
		Data  []event `json:"data"`
		Error string  `json:"error"`
	}
	if err := json.NewDecoder(io.LimitReader(res.Body, 64<<20)).Decode(&doc); err != nil {
		return nil, fmt.Errorf("module bus: bad answer: %w", err)
	}
	if !doc.OK {
		if res.StatusCode == http.StatusForbidden {
			return nil, codedError{exitConfig, doc.Error}
		}
		return nil, fmt.Errorf("module bus: %s", doc.Error)
	}
	return doc.Data, nil
}

// failed reports whether an event records something that went wrong.
func failed(e event) bool {
	switch {
	case e.Action == "core.module.run":
		st, _ := e.Payload["status"].(string)
		return st != "" && st != "ok"
	case e.Action == "core.module.invalid", e.Action == "core.module.worker.exit":
		return true
	}
	last := e.Action[strings.LastIndex(e.Action, ".")+1:]
	return last == "failed" || last == "error" || last == "rejected"
}

func keep(list []event, failures bool) []event {
	if !failures {
		return list
	}
	out := list[:0:0]
	for _, e := range list {
		if failed(e) {
			out = append(out, e)
		}
	}
	return out
}

type day struct {
	Day     string  `json:"day"`
	Weekday string  `json:"weekday"`
	Events  []event `json:"events"`
}

// byDay groups events by local calendar day, oldest first.
func byDay(list []event) []day {
	idx := map[string]int{}
	var out []day
	for _, e := range list {
		t := e.TS.Local()
		k := t.Format("2006-01-02")
		i, ok := idx[k]
		if !ok {
			i = len(out)
			idx[k] = i
			out = append(out, day{Day: k, Weekday: t.Weekday().String()})
		}
		out[i].Events = append(out[i].Events, e)
	}
	sort.SliceStable(out, func(a, b int) bool { return out[a].Day < out[b].Day })
	return out
}

type printer struct {
	w            io.Writer
	json         bool
	payloadBytes int
}

func (p *printer) doc(v any) error {
	enc := json.NewEncoder(p.w)
	enc.SetIndent("", "  ")
	return enc.Encode(v)
}

// line prints one event; verbose adds its payload as one capped JSON line.
func (p *printer) line(e event, verbose bool) {
	mark := " "
	if failed(e) {
		mark = "!"
	}
	subj := ""
	if e.Subject != "" {
		subj = "[" + one(e.Subject) + "] "
	}
	fmt.Fprintf(p.w, "%s %s #%-6d %-14s %-28s %s%s\n", mark, e.TS.Local().Format("15:04:05"), e.ID, one(e.Actor), one(e.Action), subj, one(e.Summary))
	if verbose && len(e.Payload) > 0 && p.payloadBytes > 0 {
		b, _ := json.Marshal(e.Payload)
		s := string(b)
		if len(s) > p.payloadBytes {
			s = s[:p.payloadBytes] + "…"
		}
		fmt.Fprintf(p.w, "    %s\n", clean(s))
	}
}

// clean drops control and bidirectional characters from text out of the log,
// so an event cannot move the cursor, clear the screen or reorder a line.
func clean(s string) string {
	var b bytes.Buffer
	for _, r := range s {
		switch {
		case r == '\n' || r == '\t':
			b.WriteRune(r)
		case unicode.IsControl(r), unicode.Is(unicode.Bidi_Control, r), r == ' ', r == ' ':
			b.WriteRune('�')
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

// one is clean text on a single line.
func one(s string) string { return strings.NewReplacer("\n", " ⏎ ", "\t", " ").Replace(clean(s)) }

func plural(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}
