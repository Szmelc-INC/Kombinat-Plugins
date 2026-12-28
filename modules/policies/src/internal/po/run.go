package po

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"
)

// budget stays below the core's own limit for a run.
const budget = 25 * time.Second

const help = `policies: may an actor do an action, and what does it need first

  check ACTION [--risk 0-3] [--actor NAME]
  request ACTION --detail TEXT [--risk 0-3] [--actor NAME]
  claim ID ACTION --detail TEXT [--risk 0-3] [--actor NAME]
  preview [--events N]     what the rules say to the recent event log
  rules                    the rules in force
  help

--json before the command prints one JSON document.
Exit 0 of check, request and claim: start. 8: a stamp is needed. 9: never. Anything else: do not start.
`

// API answers one JSON request.
func API(in io.Reader, out io.Writer) int {
	var r Request
	dec := json.NewDecoder(io.LimitReader(in, 1<<20))
	dec.DisallowUnknownFields()
	err := dec.Decode(&r)
	if err == nil {
		if _, tail := dec.Token(); !errors.Is(tail, io.EOF) {
			err = errors.New("text after the JSON object")
		}
	}
	if err != nil {
		return write(out, r.Op, nil, fail("invalid", "the request must be one JSON object: %v", err))
	}
	data, err := run(r)
	return write(out, r.Op, data, err)
}

func run(r Request) (any, error) {
	ctx, cancel := context.WithTimeout(context.Background(), budget)
	defer cancel()
	return handle(ctx, r)
}

func exit(data any, err error) int {
	if err != nil {
		return exitCodes[codeOf(err)]
	}
	if o, ok := data.(Outcome); ok && !o.Start {
		if o.Need == Never {
			return exitNever
		}
		return exitStamp
	}
	return 0
}

func write(out io.Writer, op string, data any, err error) int {
	doc := map[string]any{"ok": err == nil, "op": op}
	if err != nil {
		doc["error"] = map[string]string{"code": codeOf(err), "message": err.Error()}
	} else {
		doc["data"] = data
	}
	enc := json.NewEncoder(out)
	enc.SetEscapeHTML(false)
	if e := enc.Encode(doc); e != nil {
		return 1 // an answer nobody could read is no permission
	}
	return exit(data, err)
}

// CLI runs one command.
func CLI(args []string, out, errOut io.Writer) int {
	asJSON := len(args) > 0 && args[0] == "--json"
	if asJSON {
		args = args[1:]
	}
	if len(args) == 0 || args[0] == "help" || args[0] == "--help" {
		fmt.Fprint(out, help)
		if len(args) == 0 {
			return exitCodes["invalid"]
		}
		return 0
	}
	r, err := parse(args)
	var data any
	if err == nil {
		data, err = run(r)
	}
	if asJSON {
		return write(out, r.Op, data, err)
	}
	if err != nil {
		fmt.Fprintf(errOut, "policies: %s\n", err)
		return exit(nil, err)
	}
	show(out, data)
	return exit(data, nil)
}

func parse(args []string) (Request, error) {
	r := Request{Op: args[0]}
	var words []string
	for i := 1; i < len(args); i++ {
		name, flag := strings.CutPrefix(args[i], "--")
		if !flag {
			words = append(words, args[i])
			continue
		}
		if i++; i == len(args) {
			return r, fail("invalid", "--%s needs a value", name)
		}
		v := args[i]
		var err error
		switch name {
		case "risk":
			r.Risk, err = number(v)
		case "events":
			r.Events, err = number(v)
		case "actor":
			r.Actor = &v
		case "detail":
			r.Detail = &v
		default:
			return r, fail("invalid", "unknown option --%s", name)
		}
		if err != nil {
			return r, fail("invalid", "--%s: %q is not a number", name, v)
		}
	}
	if r.Op == "claim" && len(words) > 0 {
		n, err := strconv.ParseInt(words[0], 10, 64)
		if err != nil {
			return r, fail("invalid", "claim ID ACTION: %q is not a number", words[0])
		}
		r.ID, words = &n, words[1:]
	}
	if len(words) > 0 {
		r.Action, words = &words[0], words[1:]
	}
	if len(words) > 0 {
		return r, fail("invalid", "too many arguments; quote a text with blanks")
	}
	return r, nil
}

func number(s string) (*int, error) {
	n, err := strconv.Atoi(s)
	return &n, err
}

func riskText(r *int) string {
	if r == nil {
		return "unknown"
	}
	return strconv.Itoa(*r)
}

func show(out io.Writer, data any) {
	switch d := data.(type) {
	case Outcome:
		fmt.Fprintf(out, "%s: %s for %s (risk %s)\n  %s: %s\n", strings.ToUpper(d.Need), d.Action, d.Actor, riskText(d.Risk), d.Rule, d.Why)
		for _, n := range d.Notes {
			fmt.Fprintf(out, "  note: %s\n", n)
		}
		if d.Approval != nil {
			fmt.Fprintf(out, "  approval %d: %s\n", d.Approval.ID, d.Approval.State)
		}
	case Preview:
		if d.Counted == 0 {
			fmt.Fprintln(out, "No events to judge.")
			return
		}
		fmt.Fprintf(out, "%d events since %s: %d never, %d stamp, %d nothing (if each had asked first)\n",
			d.Counted, d.Since.Format("2006-01-02 15:04"), d.Needs[Never], d.Needs[Stamp], d.Needs[Nothing])
		for _, g := range d.Groups {
			fmt.Fprintf(out, "%-8s%6d  %s by %s, risk %s [%s]\n", g.Need, g.Count, g.Action, g.Actor, riskText(g.Risk), g.Rule)
		}
		if d.More > 0 {
			fmt.Fprintf(out, "and %d more kinds\n", d.More)
		}
	case map[string]any:
		c := d["config"].(Config)
		for i, list := range c.lists() {
			fmt.Fprintf(out, "risk %d  %-8s %s\n", i, c.Risk.Needs[i], strings.Join(list, " "))
		}
		fmt.Fprintf(out, "unknown %-8s\n", c.Risk.Unknown)
		for i, e := range c.Exceptions {
			if e.empty() {
				continue
			}
			reach := ""
			if e.UpToRisk != nil {
				reach = fmt.Sprintf(" up to risk %d", *e.UpToRisk)
			}
			fmt.Fprintf(out, "exceptions[%d]  %s on %s needs %s%s  %s\n", i, e.Actor, e.Action, e.Need, reach, e.Why)
		}
	}
}
