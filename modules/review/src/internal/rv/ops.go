package rv

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"
	"text/tabwriter"
)

// call is one request; every op uses the fields it names in MODULE.md.
type call struct {
	Op string `json:"op"`
	ID int64  `json:"id"`
	submission
	State    string `json:"state"`
	Limit    int    `json:"limit"`
	Decision string `json:"decision"`
	Note     string `json:"note"`
	Answer   string `json:"answer"`
	Which    string `json:"which"`
	Offset   int64  `json:"offset"`
	Size     int64  `json:"size"`
	Upload   string `json:"upload"`
	Data     string `json:"data"`
	Mark
	hasProject bool
}

const (
	maxRequest = 1 << 20
	maxList    = 1000
)

var humanOps = []string{"decide", "undo", "mark", "unmark", "draft", "tick", "sent", "upload"}

// Short is an item in a list.
type Short struct {
	ID         int64  `json:"id"`
	Project    string `json:"project"`
	Kind       string `json:"kind"`
	Title      string `json:"title"`
	State      string `json:"state"`
	Round      int    `json:"round"`
	By         string `json:"by"`
	CreatedAt  string `json:"created_at"`
	DecidedAt  string `json:"decided_at,omitempty"`
	LaterUntil string `json:"later_until,omitempty"`
	Pictures   int    `json:"pictures"`
	Marks      int    `json:"marks"`
	// Changed is left out of a list that grows too long.
	Changed []string `json:"changed,omitempty"`
}

// handle answers one request. What the human decides or writes is refused to
// every other caller before anything is read.
func handle(q call) (any, error) {
	d, err := newDesk()
	if q.Op == "config" {
		c, err := loadConfig()
		return c, err
	}
	if err != nil {
		return nil, err
	}
	if slices.Contains(humanOps, q.Op) && !d.cfg.human() {
		return nil, fail("forbidden", "%s is the human's alone (gates.human_actors)", q.Op)
	}
	item := func(x *Item, err error) (any, error) {
		if err != nil {
			return nil, err
		}
		return map[string]any{"item": x}, nil
	}
	switch q.Op {
	case "submit":
		x, twice, err := d.submit(q.submission)
		if err != nil {
			return nil, err
		}
		return map[string]any{"item": x, "duplicate": twice}, nil
	case "list":
		return d.list(q)
	case "show":
		return item(d.store.load(q.ID))
	case "image":
		return d.image(q.ID, q.Which, q.Offset)
	case "decide":
		x, err := d.decide(q.ID, q.Decision, q.Note, q.Answer)
		if err != nil {
			return nil, err
		}
		out := map[string]any{"item": x}
		if x.State == stateFix {
			out["request"] = d.request(x)
		}
		return out, nil
	case "undo":
		return item(d.undo(q.ID))
	case "withdraw":
		return item(d.withdraw(q.ID))
	case "mark":
		return item(d.mark(q.ID, q.Mark))
	case "unmark":
		return item(d.unmark(q.ID, q.N))
	case "draft":
		return item(d.draft(q.ID, q.Note))
	case "tick":
		return item(d.tick(q.ID, q.N, q.Done))
	case "sent":
		return item(d.sent(q.ID, q.Job))
	case "upload":
		return d.upload(q.ID, q.Upload, q.Offset, q.Size, q.Data)
	case "counts":
		return d.counts()
	case "answers":
		if q.Limit == 0 {
			q.Limit = 20
		}
		if q.Limit < 1 || q.Limit > 100 {
			return nil, fail("invalid", "limit must be 1 to 100")
		}
		out, err := d.answers(q.Project, !q.hasProject, q.Limit)
		return map[string]any{"answers": out}, err
	}
	return nil, fail("invalid", "op must be submit, list, show, image, decide, undo, withdraw, counts, answers, mark, unmark, draft, tick, sent, upload or config")
}

func (d *desk) list(q call) (any, error) {
	if q.Limit == 0 {
		q.Limit = 200
	}
	if q.Limit < 1 || q.Limit > maxList {
		return nil, fail("invalid", "limit must be 1 to %d", maxList)
	}
	var want []string
	if q.State != "" {
		want = strings.Split(q.State, ",")
	}
	for _, s := range want {
		if !slices.Contains(states, s) {
			return nil, fail("invalid", "state must be %s, or several with commas", strings.Join(states, ", "))
		}
	}
	all, err := d.store.all()
	if err != nil {
		return nil, err
	}
	out := []Short{}
	size := 0
	for _, x := range all {
		if q.hasProject && x.Project != q.Project || len(want) > 0 && !slices.Contains(want, x.State) || len(out) == q.Limit {
			continue
		}
		s := Short{x.ID, x.Project, x.Kind, x.Title, x.State, x.Round, x.By, x.CreatedAt, x.DecidedAt, x.LaterUntil, 0, len(x.Marks), x.Changed}
		for _, p := range []*Picture{x.Before, x.After} {
			if p != nil {
				s.Pictures++
			}
		}
		raw, _ := json.Marshal(s)
		if size += len(raw); size > answerBytes {
			s.Changed = nil
		}
		out = append(out, s)
	}
	return map[string]any{"items": out, "limits": map[string]int{"max_mb": d.cfg.Pictures.MaxMB, "refs": markRefs, "marks": d.cfg.Review.MaxMarks, "piece": pieceBytes}}, nil
}

// decode reads one strict JSON object, so that a mistyped field is an error
// and not a silent gap.
func decode(raw []byte, v any) error {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return fail("invalid", "not one JSON object with the fields of MODULE.md: %v", err)
	}
	return nil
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

func read(in io.Reader) ([]byte, error) {
	raw, err := io.ReadAll(io.LimitReader(in, maxRequest+1))
	if err == nil && len(raw) > maxRequest {
		err = fail("invalid", "the request is larger than 1 MiB")
	}
	return raw, err
}

// API answers one JSON request with one JSON document.
func API(in io.Reader, out io.Writer) int {
	var q call
	raw, err := read(in)
	if err == nil {
		err = decode(raw, &q)
	}
	var data any
	if err == nil {
		var has struct {
			Project *string `json:"project"`
		}
		_ = json.Unmarshal(raw, &has)
		q.hasProject = has.Project != nil
		data, err = handle(q)
	}
	doc, code := document(q.Op, data, err)
	_, _ = out.Write(doc)
	return code
}

const help = `review — what agents hand over for the human to look at

  submit                        a finished work or a question, as JSON on stdin
                                (kombinat module run --stdin review -- submit); fields in MODULE.md
  list [--project P] [--state S[,S...]] [--limit N]   items, newest first
  show ID                       one item
  image ID before|after         where a picture lies; with --json its first piece as base64
  answers [--project P]         answers and corrections the human asks for, newest first
  counts                        how many items of each project wait now
  withdraw ID                   take an item back that is no longer of use

  for the human alone:
  decide ID accept|later|fix|answer [TEXT...]   TEXT is the remark or the answer
  mark ID before|after X Y [W H] TEXT...        a place on a picture, in fractions 0 to 1
  unmark ID N                   remove a place
  undo ID                       take the last decision back
  config                        the merged config as JSON

  --json before the command prints the api entrypoint's JSON document.
  Exit codes: 1 internal, 2 invalid, 4 not found, 5 config, 6 conflict, 7 only for the human.
`

// CLI turns COMMAND ARGS into a request and prints its answer.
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
	if err == nil && q.Op == "submit" {
		var raw []byte
		if raw, err = read(in); err == nil {
			if len(bytes.TrimSpace(raw)) == 0 {
				err = fail("invalid", "submit reads JSON on stdin: kombinat module run --stdin review -- submit")
			} else {
				err = decode(raw, &q.submission)
			}
		}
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
		fmt.Fprintln(errOut, "review:", err)
	case q.Op == "config":
		raw, _ := json.Marshal(data)
		fmt.Fprintln(out, string(raw))
	default:
		show(out, q, data)
	}
	return code
}

func parse(args []string) (call, error) {
	q := call{Op: args[0]}
	rest := args[1:]
	wrong := fail("invalid", "wrong arguments for %s; see help", line(q.Op, 40))
	number := func(s string) (int64, error) {
		n, err := strconv.ParseInt(s, 10, 64)
		if err != nil || n < 1 {
			return 0, fail("invalid", "%q is not a number of an item or a place", line(s, 40))
		}
		return n, nil
	}
	var err error
	switch q.Op {
	case "submit", "counts", "config":
		if len(rest) != 0 {
			return q, wrong
		}
		return q, nil
	case "list", "answers":
		for ; len(rest) >= 2; rest = rest[2:] {
			switch {
			case rest[0] == "--project":
				q.Project, q.hasProject = rest[1], true
			case rest[0] == "--state" && q.Op == "list":
				q.State = rest[1]
			case rest[0] == "--limit":
				if q.Limit, err = strconv.Atoi(rest[1]); err != nil || q.Limit < 1 {
					return q, fail("invalid", "--limit must be a number")
				}
			default:
				return q, wrong
			}
		}
		if len(rest) != 0 {
			return q, wrong
		}
		return q, nil
	case "show", "undo", "withdraw", "image", "decide", "mark", "unmark":
	default:
		return q, fail("invalid", "unknown command %q; see help", line(q.Op, 40))
	}
	if len(rest) == 0 {
		return q, wrong
	}
	if q.ID, err = number(rest[0]); err != nil {
		return q, err
	}
	rest = rest[1:]
	switch q.Op {
	case "image":
		if len(rest) != 1 {
			return q, wrong
		}
		q.Which = rest[0]
	case "decide":
		if len(rest) == 0 {
			return q, wrong
		}
		q.Decision, q.Note = rest[0], strings.Join(rest[1:], " ")
	case "unmark":
		if len(rest) != 1 {
			return q, wrong
		}
		n, err := number(rest[0])
		q.N = int(n)
		return q, err
	case "mark":
		if len(rest) < 4 {
			return q, wrong
		}
		q.Picture = rest[0]
		var at []float64
		for _, s := range rest[1:min(len(rest), 5)] {
			v, err := strconv.ParseFloat(s, 64)
			if err != nil {
				break
			}
			at = append(at, v)
		}
		if len(at) < 2 {
			return q, wrong
		}
		q.X, q.Y = at[0], at[1]
		used := 3
		if len(at) == 4 {
			q.W, q.H, used = at[2], at[3], 5
		}
		q.Text = strings.Join(rest[used:], " ")
		if strings.TrimSpace(q.Text) == "" {
			return q, fail("invalid", "the remark is empty")
		}
	default:
		if len(rest) != 0 {
			return q, wrong
		}
	}
	return q, nil
}

func show(out io.Writer, q call, data any) {
	if q.Op == "counts" {
		for p, n := range data.(map[string]int) {
			if p == "" {
				p = "(no project)"
			}
			fmt.Fprintf(out, "%s %d\n", p, n)
		}
		return
	}
	m := data.(map[string]any)
	if paths, ok := m["paths"].([]string); ok {
		fmt.Fprintln(out, strings.Join(paths, "\n"))
		return
	}
	if all, ok := m["answers"].([]Answer); ok {
		if len(all) == 0 {
			fmt.Fprintln(out, "no answers and no corrections")
		}
		for _, a := range all {
			fmt.Fprintf(out, "== %d %s: %s\n", a.ID, a.State, a.Title)
			if a.Sent != 0 {
				fmt.Fprintf(out, "[already with an agent: worker job %d]\n", a.Sent)
			}
			fmt.Fprintf(out, "%s\n\n", a.Answer+a.Text)
		}
		return
	}
	if all, ok := m["items"].([]Short); ok {
		if len(all) == 0 {
			fmt.Fprintln(out, "nothing here")
		}
		tw := tabwriter.NewWriter(out, 0, 4, 2, ' ', 0)
		defer tw.Flush()
		for _, x := range all {
			fmt.Fprintf(tw, "%d\t%s\t%s\t%s\t%s\n", x.ID, x.State, x.Kind, x.Project, x.Title)
		}
		return
	}
	x := m["item"].(*Item)
	if twice, _ := m["duplicate"].(bool); twice {
		fmt.Fprintf(out, "item %d waits already under this title; nothing was added (\"replaces\": %d puts a new version in its place)\n", x.ID, x.ID)
		return
	}
	fmt.Fprintf(out, "item %d, round %d, %s: %s\n", x.ID, x.Round, x.State, x.Title)
	if q.Op == "submit" && x.Kind == "work" && x.Before == nil && x.After == nil {
		fmt.Fprintln(out, "no picture: the page says so to the human")
	}
	if text, ok := m["request"].(string); ok {
		fmt.Fprintf(out, "\n%s\n", text)
	}
	if q.Op != "show" {
		return
	}
	for _, p := range [][2]string{{"project", x.Project}, {"by", x.By}, {"how", x.How}, {"next", x.Next}, {"note", x.Note}, {"answer", x.Answer}} {
		if p[1] != "" {
			fmt.Fprintf(out, "%s: %s\n", p[0], p[1])
		}
	}
	for _, l := range []struct {
		name string
		all  []string
	}{{"checked", x.Checked}, {"unseen", x.Unseen}, {"changed", x.Changed}} {
		for _, s := range l.all {
			fmt.Fprintf(out, "%s: %s\n", l.name, s)
		}
	}
	for _, o := range x.Options {
		fmt.Fprintf(out, "option: %s (%s)\n", o.Label, o.About)
	}
}
