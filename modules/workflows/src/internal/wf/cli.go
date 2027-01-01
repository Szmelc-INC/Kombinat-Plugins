package wf

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

const help = `workflows — agent steps, loops, checks and human gates as definitions, and their live runs

  definitions                    the library: built-in and saved workflows
  definition NAME                one definition as JSON
  validate SOURCE                check a definition; SOURCE is --file PATH or --stdin
  save SOURCE | forget NAME      keep a definition in the library, or drop a saved one
  create NAME | create SOURCE    a draft; [--title T] [--dir PATH] [--set NAME=VALUE]...
                                 [--text-agent A] [--full-agent A] [--start]
  list | get RUN                 runs with what waits for the human; one run with its steps
  start RUN                      start a draft
  begin RUN [STEP]               start a stage that waits for you
  approve RUN [STEP] [--note T]  accept a stage or pass a gate
  reject RUN [STEP] --note T     ask for changes; a refused gate stops the run
  reopen RUN STEP --note T       send an accepted stage back; later ones are done again
  retry RUN [STEP] [--note T]    try what failed again
  note RUN --note T              a note for the whole project, kept word for word
  tell RUN STEP --note T         write to the agent of a step that has not started yet (gates.tell_actors)
  pause | resume | stop | remove RUN
  revoke RUN                     take back the one approval of the whole run, and pause it
  handoff RUN | text RUN STEP    the project's handoff; a whole report
  request SOURCE                 any request of the api entrypoint
  status | tick | config         is the engine alive; one turn by hand; the merged config

  --json before the command prints the api entrypoint's JSON document.
  Exit codes: 0 ok, 1 internal, 2 invalid, 3 not found, 4 conflict, 5 config, 7 forbidden.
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
	q, err := parse(args, in)
	var data any
	if err == nil {
		data, err = handle(q)
	}
	doc, code := document(q.Op, data, err)
	switch {
	case asJSON:
		_, _ = out.Write(doc)
	case err != nil:
		fmt.Fprintln(errOut, "workflows:", err)
	default:
		show(out, q, data)
	}
	return code
}

func parse(args []string, in io.Reader) (request, error) {
	q := request{Op: args[0], Inputs: map[string]string{}}
	var words []string
	var source []byte
	for i := 1; i < len(args); i++ {
		a := args[i]
		if !strings.HasPrefix(a, "--") {
			words = append(words, a)
			continue
		}
		switch a {
		case "--start":
			q.Start = true
			continue
		case "--stdin":
			raw, err := io.ReadAll(io.LimitReader(in, maxRequest))
			if err != nil {
				return q, err
			}
			source = raw
			continue
		}
		if i+1 == len(args) {
			return q, fail("invalid", "%s needs a value, or is unknown; see help", a)
		}
		v := args[i+1]
		i++
		switch a {
		case "--file":
			c, err := loadConfig()
			if err != nil {
				return q, err
			}
			if !c.human() || !filepath.IsAbs(v) {
				return q, fail("invalid", "--file takes an absolute path, from the human only; others use --stdin")
			}
			f, err := os.Open(v)
			if err != nil {
				return q, fail("not_found", "%v", err)
			}
			source, err = io.ReadAll(io.LimitReader(f, maxRequest))
			f.Close()
			if err != nil {
				return q, err
			}
		case "--title":
			q.Title = v
		case "--dir":
			q.Dir = v
		case "--note":
			q.Note = v
		case "--text-agent":
			q.Agents.Text = v
		case "--full-agent":
			q.Agents.Full = v
		case "--set":
			k, val, ok := strings.Cut(v, "=")
			if !ok {
				return q, fail("invalid", "--set takes NAME=VALUE")
			}
			q.Inputs[k] = val
		default:
			return q, fail("invalid", "unknown flag %s; see help", a)
		}
	}
	take := func(least, most int) error {
		if len(words) < least || len(words) > most {
			return fail("invalid", "%s takes %d to %d word(s); see help", q.Op, least, most)
		}
		return nil
	}
	switch q.Op {
	case "definitions", "list", "status", "tick", "config":
		return q, take(0, 0)
	case "definition", "forget":
		if err := take(1, 1); err != nil {
			return q, err
		}
		q.Name = words[0]
		return q, nil
	case "validate", "save", "request", "create":
		if q.Op == "create" && source == nil {
			if err := take(1, 1); err != nil {
				return q, err
			}
			q.Name = words[0]
			return q, nil
		}
		if source == nil {
			return q, fail("invalid", "%s needs --file PATH or --stdin", q.Op)
		}
		if q.Op == "request" {
			return readRequest(strings.NewReader(string(source)))
		}
		if !json.Valid(source) {
			return q, fail("invalid", "the definition is not valid JSON")
		}
		q.Definition = source
		return q, take(0, 0)
	case "get", "start", "begin", "approve", "reject", "reopen", "retry", "tell", "note", "pause", "resume", "revoke", "stop", "remove", "handoff", "text":
		if err := take(1, 2); err != nil {
			return q, err
		}
		id, err := strconv.ParseInt(words[0], 10, 64)
		if err != nil || id < 1 {
			return q, fail("invalid", "%q is not a run number", words[0])
		}
		q.ID = id
		if len(words) == 2 {
			q.Step = words[1]
		}
		return q, nil
	}
	return q, fail("invalid", "unknown command %q; see help", args[0])
}

func show(out io.Writer, q request, data any) {
	switch d := data.(type) {
	case runView:
		fmt.Fprintf(out, "run %d: %s (%s, %s), %d of %d jobs\n", d.ID, d.Title, d.Workflow, d.Status, d.Jobs, d.Budget)
		if d.Error != "" {
			fmt.Fprintln(out, "  "+d.Error)
		}
		if x := d.Stamp; x != nil {
			switch x.State {
			case stampPending:
				fmt.Fprintf(out, "  approval %d of the whole run waits for you\n", x.ID)
			case stampActive:
				fmt.Fprintf(out, "  approval %d covers the whole run until %s, at most %d jobs\n", x.ID, x.Until, x.MaxJobs)
			case stampOff:
				fmt.Fprintln(out, "  no approval for the whole run, each job asks: "+x.Error)
			default:
				if x.Error != "" {
					fmt.Fprintln(out, "  the approval of the whole run could not be asked for yet: "+x.Error)
				}
			}
		}
		for _, s := range d.Steps {
			more := ""
			if s.Job != nil {
				more = fmt.Sprintf("  %s job %d %s", s.Job.Module, s.Job.ID, s.Job.State)
				if s.Job.Why != "" {
					more += ": " + s.Job.Why
				}
			}
			if s.Error != "" {
				more += "  " + s.Error
			}
			fmt.Fprintf(out, "  %-9s %s%s  %s%s\n", s.Status, strings.Repeat("  ", s.Depth), s.Path, s.Title, more)
		}
		if d.Coordinator != nil && d.Coordinator.Word != "" {
			fmt.Fprintln(out, "coordinator: "+d.Coordinator.Word)
		}
		for _, w := range d.Waits {
			fmt.Fprintln(out, strings.TrimSpace("waits for you: "+w.What+" "+w.Step))
		}
		if d.Output != "" {
			fmt.Fprintln(out, "\n"+d.Output)
		}
	case map[string]any:
		if runs, ok := d["runs"].([]runHead); ok {
			if len(runs) == 0 {
				fmt.Fprintln(out, "no runs")
			}
			for _, r := range runs {
				wait := ""
				if len(r.Waits) > 0 {
					wait = "  waits for you: " + r.Waits[0].What
				}
				fmt.Fprintf(out, "%4d  %-8s %d/%d  %s%s\n", r.ID, r.Status, r.Done, r.Total, r.Title, wait)
			}
			if d["engine"] == false {
				fmt.Fprintln(out, "the engine is not running: grant workflows:worker and run kombinat serve")
			}
			return
		}
		if list, ok := d["definitions"].([]entry); ok {
			for _, e := range list {
				fmt.Fprintf(out, "%-18s %-9s %s\n", e.Name, e.Source, e.Title)
			}
			return
		}
		if q.Op == "handoff" {
			fmt.Fprintln(out, d["text"])
			return
		}
		if q.Op == "text" {
			fmt.Fprintln(out, d["report"])
			return
		}
		if def, ok := d["definition"]; ok {
			data = def
		}
		pretty(out, data)
	default:
		pretty(out, data)
	}
}

func pretty(out io.Writer, v any) {
	enc := json.NewEncoder(out)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	_ = enc.Encode(v)
}
