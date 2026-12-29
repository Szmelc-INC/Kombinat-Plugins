package ses

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"time"
)

// request is one call; every op uses the fields it names in MODULE.md.
type request struct {
	Op     string `json:"op"`
	ID     string `json:"id"`
	Path   string `json:"path"`
	Before *int64 `json:"before"`
	After  *int64 `json:"after"`
	Offset int64  `json:"offset"`
	Block  int    `json:"block"`
	Part   *int   `json:"part"`
}

const maxRequest = 64 << 10

// handle answers one request. Lists are for every caller; the words of a
// conversation and files on the disk are for the human only.
func handle(q request) (any, error) {
	c, err := loadConfig()
	if err != nil {
		return nil, err
	}
	switch q.Op {
	case "config":
		return c, nil
	case "list", "history":
		r := newReading(c)
		defer r.save()
		if q.Op == "history" {
			return map[string]any{"sessions": withLocal(r.History())}, nil
		}
		all := withLocal(r.List())
		counts := map[string]int{}
		for _, s := range statuses[:5] {
			counts[s] = 0
		}
		for _, s := range all {
			counts[s.Status]++
		}
		return map[string]any{"sessions": all, "counts": counts, "sources": len(r.src), "at": time.Now().UTC().Format(time.RFC3339),
			"lost": withLocal(lostNow(all, c.lostRules()))}, nil
	case "page", "text", "picture", "files", "file", "hide":
	default:
		return nil, fail("invalid", "op must be list, history, page, text, picture, files, file, hide or config")
	}
	if !c.human() {
		return nil, fail("forbidden", "only the human reads whole conversations or hides one")
	}
	if q.Op == "hide" {
		if q.ID == "" {
			return nil, fail("invalid", "hide needs the id of a conversation, or \"all\"")
		}
		id := q.ID
		if id == "all" {
			id = ""
		}
		n, err := hide(id, c.lostRules())
		return map[string]any{"hidden": n}, err
	}
	name, err := newReading(c).file(q.ID)
	if err != nil {
		return nil, err
	}
	switch q.Op {
	case "page":
		if q.After != nil {
			if *q.After < 0 {
				return nil, fail("invalid", "after must be a position in the conversation")
			}
			return forward(name, *q.After)
		}
		end := int64(-1)
		if q.Before != nil {
			end = max(0, *q.Before)
		}
		return back(name, end, c.Reader.PageEntries)
	case "text":
		s, err := whole(name, q.Offset, q.Block)
		return map[string]any{"text": s}, err
	case "picture":
		part := -1
		if q.Part != nil {
			part = *q.Part
		}
		kind, data, err := picture(name, Picture{q.Offset, q.Block, part})
		return map[string]any{"type": kind, "data": data}, err
	case "files":
		all, err := files(name)
		return map[string]any{"files": all}, err
	}
	return fileText(name, q.Path)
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

// API answers one JSON request with one JSON document.
func API(in io.Reader, out io.Writer) int {
	var q request
	raw, err := io.ReadAll(io.LimitReader(in, maxRequest))
	if err == nil {
		if jerr := json.Unmarshal(raw, &q); jerr != nil {
			err = fail("invalid", "the api entrypoint reads one JSON request on stdin, for example {\"op\":\"list\"}")
		}
	}
	var data any
	if err == nil {
		data, err = handle(q)
	}
	doc, code := document(q.Op, data, err)
	_, _ = out.Write(doc)
	return code
}

const help = `sessions — coding-agent sessions on this machine: what runs, what waits for you, what came before

  list                     running and background sessions, most urgent first; then what was open and is gone
  hide ID|all              take conversations off that last part (human only)
  history                  past conversations, newest first
  page ID [--before N | --after N]   a page of one conversation (human only)
  files ID                 the files a session wrote or edited (human only)
  file ID PATH             one of those files as it is on the disk (human only)
  watch-once               one pass of the watcher by hand: prints what changed, reports nothing
  config                   the merged config as JSON

  --json before the command prints the api entrypoint's JSON document.
  Exit codes: 0 ok, 1 internal, 2 invalid, 3 not found, 5 config, 7 forbidden.
`

// CLI turns VERB ARGS into a request and prints its answer.
func CLI(args []string, out, errOut io.Writer) int {
	asJSON := len(args) > 0 && args[0] == "--json"
	if asJSON {
		args = args[1:]
	}
	if len(args) == 0 || args[0] == "help" || args[0] == "--help" || args[0] == "-h" {
		fmt.Fprint(out, help)
		return 0
	}
	q, err := parse(args)
	var data any
	if err == nil {
		if q.Op == "watch-once" {
			var changes []change
			changes, err = lookOnce()
			data = map[string]any{"changes": changes}
		} else {
			data, err = handle(q)
		}
	}
	doc, code := document(q.Op, data, err)
	if asJSON || (err == nil && q.Op == "config") {
		if q.Op == "config" && !asJSON {
			doc, _ = json.Marshal(data)
			doc = append(doc, '\n')
		}
		_, _ = out.Write(doc)
		return code
	}
	if err != nil {
		fmt.Fprintln(errOut, "sessions:", err)
		return code
	}
	show(out, data)
	return 0
}

func parse(args []string) (request, error) {
	q := request{Op: args[0]}
	want := map[string]int{"list": 0, "history": 0, "config": 0, "watch-once": 0, "page": 1, "files": 1, "hide": 1, "file": 2}
	n, known := want[q.Op]
	if !known {
		return q, fail("invalid", "unknown command %q; see help", args[0])
	}
	var words []string
	for i := 1; i < len(args); i++ {
		if q.Op == "page" && (args[i] == "--before" || args[i] == "--after") {
			if i+1 == len(args) {
				return q, fail("invalid", "%s needs a number", args[i])
			}
			v, err := strconv.ParseInt(args[i+1], 10, 64)
			if err != nil {
				return q, fail("invalid", "%s needs a number", args[i])
			}
			if args[i] == "--before" {
				q.Before = &v
			} else {
				q.After = &v
			}
			i++
			continue
		}
		words = append(words, args[i])
	}
	if len(words) != n {
		return q, fail("invalid", "%s takes %d argument(s); see help", q.Op, n)
	}
	if n > 0 {
		q.ID = words[0]
	}
	if n > 1 {
		q.Path = words[1]
	}
	return q, nil
}

func show(out io.Writer, data any) {
	switch d := data.(type) {
	case Page:
		for _, e := range d.Entries {
			fmt.Fprintf(out, "== %s %s %s\n%s\n", e.Kind, e.At, e.Tool, e.Text)
			if e.Detail != "" {
				fmt.Fprintln(out, e.Detail)
			}
		}
		if d.More {
			fmt.Fprintf(out, "-- older: --before %d; newer: --after %d\n", d.Start, d.End)
		}
	case map[string]any:
		if n, ok := d["hidden"].(int); ok {
			fmt.Fprintf(out, "hidden: %d\n", n)
		} else if ss, ok := d["sessions"].([]Session); ok {
			if len(ss) == 0 {
				fmt.Fprintln(out, "no sessions")
			}
			if lost, _ := d["lost"].([]Session); len(lost) > 0 {
				defer func() {
					fmt.Fprintln(out, "were open and are gone; a command takes each up again:")
					for _, s := range lost {
						fmt.Fprintf(out, "%s  %-16s %s\n         %s\n", s.ID, s.Project, s.Title, s.Resume)
					}
				}()
			}
			for _, s := range ss {
				fmt.Fprintf(out, "%-8s %s  %-16s %s\n", s.Status, s.ID, s.Project, s.Title)
				if s.Reason != "" {
					fmt.Fprintln(out, "         "+s.Reason)
				}
			}
		} else if fs, ok := d["files"].([]File); ok {
			for _, f := range fs {
				fmt.Fprintf(out, "%s  writes %d, edits %d  %s\n", f.At, f.Writes, f.Edits, line(f.Path, 1000))
			}
		} else if cs, ok := d["changes"].([]change); ok {
			for _, c := range cs {
				fmt.Fprintf(out, "%s %s %s\n", c.What, c.ID, c.Title)
			}
		} else if t, ok := d["text"].(string); ok {
			fmt.Fprintln(out, t)
		} else {
			raw, _ := json.Marshal(d)
			fmt.Fprintln(out, string(raw))
		}
	default:
		raw, _ := json.Marshal(d)
		fmt.Fprintln(out, string(raw))
	}
}

func logf(out io.Writer, format string, a ...any) {
	fmt.Fprintf(out, "%s "+format+"\n", append([]any{time.Now().Format(time.RFC3339)}, a...)...)
}

func hasData() error {
	if os.Getenv("KOMBINAT_DATA") == "" {
		return fail("config", "KOMBINAT_DATA must name the module's data directory: run through kombinat")
	}
	return nil
}
