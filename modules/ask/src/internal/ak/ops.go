package ak

import (
	"encoding/json"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"
)

// request is one call; every op uses the fields it names in MODULE.md.
type request struct {
	Op     string   `json:"op"`
	ID     int64    `json:"id"`
	Agents []string `json:"agents"`
	Agent  string   `json:"agent"`
	Prompt string   `json:"prompt"`
	Share  bool     `json:"share"`
	Limit  int      `json:"limit"`

	wait  int  // cli only: seconds, 0 = do not wait
	stdin bool // cli only
}

const (
	maxRequest   = 512 << 10
	defaultLimit = 50
)

// handle answers one request.
func handle(q request) (any, error) {
	if q.Op == "config" {
		return loadConfig()
	}
	if !slices.Contains([]string{"agents", "ask", "show", "wait", "list", "answer"}, q.Op) {
		return nil, fail("invalid", "op must be agents, ask, show, list, answer or config")
	}
	d, err := newDesk()
	if err != nil {
		return nil, err
	}
	switch q.Op {
	case "agents":
		all, warnings, err := d.agents()
		return map[string]any{"agents": all, "warnings": warnings, "max_agents": d.cfg.Ask.MaxAgents, "prompt_max_bytes": d.cfg.Ask.PromptMaxBytes}, err
	case "list":
		if q.Limit == 0 {
			q.Limit = defaultLimit
		}
		if q.Limit < 1 || q.Limit > 200 {
			return nil, fail("invalid", "limit must be 1 to 200")
		}
		all, err := d.list(q.Limit)
		return map[string]any{"questions": all}, err
	case "answer":
		text, err := d.whole(q.ID, q.Agent)
		return map[string]any{"text": text}, err
	case "ask":
		asked, err := d.ask(q.Agents, q.Prompt, q.Share)
		if err != nil {
			return nil, err
		}
		q.ID = asked.ID
		if q.wait == 0 {
			asked.State = asked.status()
			return map[string]any{"question": asked}, nil
		}
	}
	if q.wait < 0 {
		q.wait = d.cfg.Wait.Seconds
	}
	got, err := d.wait(q.ID, q.wait)
	return map[string]any{"question": got}, err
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

// API answers one JSON request with one JSON document. It never waits, and the
// state of a question is data, not an exit code.
func API(in io.Reader, out io.Writer) int {
	var q request
	raw, err := io.ReadAll(io.LimitReader(in, maxRequest))
	if err == nil && json.Unmarshal(raw, &q) != nil {
		err = fail("invalid", "the api entrypoint reads one JSON request on stdin, for example {\"op\":\"list\"}")
	}
	if err == nil && q.Op == "wait" {
		err = fail("invalid", "waiting is for the cli; ask for show again")
	}
	var data any
	if err == nil {
		data, err = handle(q)
	}
	doc, code := document(q.Op, data, err)
	_, _ = out.Write(doc)
	return code
}

const help = `ask — one question to several agents at once, their answers side by side

  agents                        who can be asked, and where the question goes
  ask [--share] [--wait] AGENT[,AGENT...] QUESTION...
                                send a question and return at once with its number;
                                - as QUESTION reads it from stdin (kombinat module run --stdin ask -- ...);
                                --share agrees to agents that share questions with third parties
  show ID                       the question and the answers so far
  wait ID [SECONDS]             the same, after waiting for the answers (at most 24 seconds)
  answer ID AGENT               one answer alone and in full
  list [--limit N]              past questions, newest first
  config                        the merged config as JSON

  --json before the command prints the api entrypoint's JSON document.
  Exit codes of ask, show and wait: 0 everybody answered, 1 somebody failed, 3 somebody has not answered yet.
  Errors of every command: 1 internal, 2 invalid, 4 not found, 5 config.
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
	if err == nil && q.stdin {
		var raw []byte
		raw, err = io.ReadAll(io.LimitReader(in, maxRequest))
		q.Prompt = string(raw)
	}
	var data any
	if err == nil {
		data, err = handle(q)
	}
	if err != nil {
		doc, code := document(q.Op, nil, err)
		if asJSON {
			_, _ = out.Write(doc)
		} else {
			fmt.Fprintln(errOut, "ask:", err)
		}
		return code
	}
	if q.Op == "config" && !asJSON {
		raw, _ := json.Marshal(data)
		fmt.Fprintln(out, string(raw))
		return 0
	}
	if asJSON {
		doc, _ := document(q.Op, data, nil)
		_, _ = out.Write(doc)
	} else {
		show(out, q, data)
	}
	if m, ok := data.(map[string]any); ok {
		if x, ok := m["question"].(*Question); ok {
			return map[string]int{allAnswered: 0, someFailed: 1, stillWaiting: 3}[x.status()]
		}
	}
	return 0
}

func parse(args []string) (request, error) {
	q := request{Op: args[0]}
	rest := args[1:]
	number := func(s, what string, max int) (int, error) {
		n, err := strconv.Atoi(s)
		if err != nil || n < 1 || n > max {
			return 0, fail("invalid", "%s must be a number from 1 to %d", what, max)
		}
		return n, nil
	}
	question := func(s string) error {
		n, err := strconv.ParseInt(s, 10, 64)
		if err != nil || n < 1 {
			return fail("invalid", "%q is not the number of a question", line(s, 40))
		}
		q.ID = n
		return nil
	}
	var err error
	switch {
	case q.Op == "ask":
		for len(rest) > 0 && strings.HasPrefix(rest[0], "--") {
			switch rest[0] {
			case "--share":
				q.Share = true
			case "--wait":
				q.wait = -1
			default:
				return q, fail("invalid", "unknown flag %s; see help", line(rest[0], 40))
			}
			rest = rest[1:]
		}
		if len(rest) < 2 {
			return q, fail("invalid", "ask needs agents and a question: ask claude,codex \"QUESTION\"")
		}
		if last := rest[len(rest)-1]; last == "--share" || last == "--wait" {
			return q, fail("invalid", "nothing was sent: %s goes before the agents", last)
		}
		q.Agents, q.Prompt = strings.Split(rest[0], ","), strings.Join(rest[1:], " ")
		q.stdin = q.Prompt == "-"
	case (q.Op == "agents" || q.Op == "config" || q.Op == "list") && len(rest) == 0:
	case q.Op == "list" && len(rest) == 2 && rest[0] == "--limit":
		q.Limit, err = number(rest[1], "--limit", 200)
	case q.Op == "show" && len(rest) == 1:
		err = question(rest[0])
	case q.Op == "wait" && (len(rest) == 1 || len(rest) == 2):
		q.wait = -1
		if err = question(rest[0]); err == nil && len(rest) == 2 {
			q.wait, err = number(rest[1], "SECONDS", maxWait)
		}
	case q.Op == "answer" && len(rest) == 2:
		q.Agent, err = rest[1], question(rest[0])
	case slices.Contains([]string{"agents", "config", "list", "show", "wait", "answer"}, q.Op):
		return q, fail("invalid", "wrong arguments for %s; see help", q.Op)
	default:
		return q, fail("invalid", "unknown command %q; see help", line(q.Op, 40))
	}
	return q, err
}

var placeWords = map[string]string{
	placeLocal:    "stays on this machine",
	placeProvider: "goes to its provider",
	placeShared:   "! SHARED WITH THIRD PARTIES",
}

func show(out io.Writer, q request, data any) {
	m := data.(map[string]any)
	if text, ok := m["text"].(string); ok {
		fmt.Fprintln(out, text)
		return
	}
	if x, ok := m["question"].(*Question); ok {
		showQuestion(out, q, x)
		return
	}
	tw := tabwriter.NewWriter(out, 0, 4, 2, ' ', 0)
	defer tw.Flush()
	if all, ok := m["agents"].([]Agent); ok {
		if len(all) == 0 {
			fmt.Fprintln(tw, "the fleet has no read-tier agent")
		}
		for _, a := range all {
			what := a.Description
			if !a.Available {
				what = "cannot run here: " + a.Missing
			}
			fmt.Fprintf(tw, "%s\t%s\t%s\n", a.Name, placeWords[a.Place], what)
		}
		for _, w := range m["warnings"].([]string) {
			fmt.Fprintln(tw, "warning: "+w)
		}
		return
	}
	all := m["questions"].([]*Question)
	if len(all) == 0 {
		fmt.Fprintln(tw, "no questions yet")
	}
	for _, x := range all {
		var names []string
		for _, a := range x.Answers {
			names = append(names, a.Agent)
		}
		fmt.Fprintf(tw, "%d\t%s\t%s\t%s\t%s\n", x.ID, x.Created, x.State, strings.Join(names, ","), x.Title)
	}
}

func showQuestion(out io.Writer, q request, x *Question) {
	fmt.Fprintf(out, "question %d: %s\n", x.ID, x.Title)
	brief := q.Op == "ask" && q.wait == 0
	for _, a := range x.Answers {
		facts := []string{}
		if a.Place == placeShared {
			facts = append(facts, "shared with third parties")
		}
		if a.WallMS > 0 {
			facts = append(facts, (time.Duration(a.WallMS) * time.Millisecond).Round(100*time.Millisecond).String())
		}
		tail := ""
		if len(facts) > 0 {
			tail = " (" + strings.Join(facts, ", ") + ")"
		}
		state := map[string]string{stateSending: "being sent", statePending: "waits for an approval", stateQueued: "queued",
			stateRunning: "working", stateFailed: "failed", stateCancelled: "cancelled", stateDone: "answered"}[a.State]
		if a.Job != 0 {
			state += fmt.Sprintf(", worker job %d", a.Job)
		}
		for _, why := range []string{a.Wait, a.Error} {
			if why != "" {
				state += ": " + why
			}
		}
		if brief {
			fmt.Fprintf(out, "  %s%s: %s\n", a.Agent, tail, state)
			continue
		}
		fmt.Fprintf(out, "\n== %s%s\n", a.Agent, tail)
		if a.State != stateDone || a.Error != "" {
			fmt.Fprintf(out, "[%s]\n", state)
			continue
		}
		fmt.Fprintln(out, a.Text)
		if a.Cut {
			fmt.Fprintf(out, "[shortened; all of it: answer %d %s]\n", x.ID, a.Agent)
		} else if a.Truncated {
			fmt.Fprintln(out, "[the agent said more than is kept]")
		}
	}
	if x.Note != "" {
		fmt.Fprintf(out, "\nthe worker could not be asked: %s\n", x.Note)
	}
	if x.status() == stillWaiting {
		fmt.Fprintf(out, "\nnot everybody has answered; continue with: kombinat module run ask -- wait %d\n", x.ID)
	}
}
