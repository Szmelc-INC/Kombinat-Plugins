package sk

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"
)

// request is one call; every op uses the fields it names in MODULE.md.
type request struct {
	Op     string `json:"op"`
	Key    string `json:"key"`
	Query  string `json:"query"`
	Source string `json:"source"`
	Usable bool   `json:"usable"`
	From   int    `json:"from"`
}

const (
	maxRequest = 64 << 10
	// The core cuts a run's output at 1 MiB; both stay well below it.
	maxPage = 600 << 10
	maxText = 900 << 10
)

// Listing is one page of the registry.
type Listing struct {
	Skills  []Skill  `json:"skills"`
	Total   int      `json:"total"`
	Next    int      `json:"next,omitempty"`
	Sources []Source `json:"sources"`
	// Unknown says why modules have the status "unknown".
	Unknown string `json:"unknown,omitempty"`
}

// Content is one skill with its bytes: Text when they are UTF-8, else Base64.
type Content struct {
	Skill
	Text   *string `json:"text,omitempty"`
	Base64 string  `json:"base64,omitempty"`
	raw    []byte
}

func handle(q request) (any, error) {
	r, err := open()
	if err != nil {
		return nil, err
	}
	switch q.Op {
	case "config":
		return r.cfg, nil
	case "list":
		return r.list(q)
	case "read":
		sk, data, err := r.find(q.Key)
		if err != nil {
			return nil, err
		}
		c := Content{Skill: sk, raw: data}
		text := string(data)
		if c.Text = &text; !utf8.Valid(data) || len(encode(c)) > maxText {
			c.Text, c.Base64 = nil, base64.StdEncoding.EncodeToString(data)
		}
		return c, nil
	}
	return nil, fail("invalid", "op must be list, read or config")
}

func (r *registry) list(q request) (Listing, error) {
	if q.Source != "" && !slices.ContainsFunc(r.sources, func(s source) bool { return s.Name == q.Source }) {
		return Listing{}, fail("not_found", "no source %q", oneLine(q.Source))
	}
	if q.From < 0 {
		return Listing{}, fail("invalid", "from must not be negative")
	}
	all, sources := r.all()
	words := strings.Fields(strings.ToLower(q.Query))
	var first, rest []Skill // a hit in the name comes before one in the description
	for _, s := range all {
		if q.Source != "" && s.Source != q.Source || q.Usable && !usable(s) {
			continue
		}
		name := strings.ToLower(s.Name + " " + s.Key)
		in := func(text string) bool {
			return !slices.ContainsFunc(words, func(w string) bool { return !strings.Contains(text, w) })
		}
		if in(name) {
			first = append(first, s)
		} else if in(name + " " + strings.ToLower(s.Description)) {
			rest = append(rest, s)
		}
	}
	hits := append(first, rest...)
	out := Listing{Skills: []Skill{}, Total: len(hits), Sources: sources, Unknown: r.unknown}
	size := 0
	for i := q.From; i < len(hits); i++ {
		if size += len(encode(hits[i])); size > maxPage && len(out.Skills) > 0 {
			out.Next = i
			break
		}
		out.Skills = append(out.Skills, hits[i])
	}
	return out, nil
}

// usable drops broken skills and those of modules known to be off.
func usable(s Skill) bool {
	return s.Valid && (s.Status == "ready" || s.Status == "running" || s.Status == "unknown")
}

func encode(v any) []byte {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(v)
	return b.Bytes()
}

func document(op string, data any, err error) ([]byte, int) {
	if err != nil {
		code := codeOf(err)
		return encode(map[string]any{"ok": false, "op": op, "error": map[string]string{"code": code, "message": err.Error()}}), exitCodes[code]
	}
	return encode(map[string]any{"ok": true, "op": op, "data": data}), 0
}

// API answers one JSON request with one JSON document.
func API(in io.Reader, out io.Writer) int {
	var q request
	var data any
	raw, err := io.ReadAll(io.LimitReader(in, maxRequest))
	if err == nil {
		if json.Unmarshal(raw, &q) != nil {
			err = fail("invalid", "the api entrypoint reads one JSON request on stdin, for example {\"op\":\"list\"}")
		} else {
			data, err = handle(q)
		}
	}
	doc, code := document(q.Op, data, err)
	_, _ = out.Write(doc)
	return code
}

const help = `skills — a read-only registry of SKILL.md skills: the ones modules ship and the ones in directories you name

  list [WORDS...]          skills; with WORDS only those that have every word in the key, name or description
       --usable            without broken skills and skills of modules that are off
       --source NAME       only one source: module, or a name from sources.dirs
       --from N            continue a long list
  read KEY                 the SKILL.md byte for byte; KEY as list shows it, or a name only one skill has
  config                   the merged config as JSON

  --json before the command prints the api entrypoint's JSON document.
  Exit codes: 0 ok, 1 internal, 2 invalid, 3 not found, 5 config, 6 refused (a link, too large, unreadable).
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
		data, err = handle(q)
	}
	doc, code := document(q.Op, data, err)
	if asJSON {
		_, _ = out.Write(doc)
		return code
	}
	if err != nil {
		fmt.Fprintln(errOut, "skills:", err)
		return code
	}
	switch d := data.(type) {
	case Listing:
		show(out, errOut, d)
	case Content:
		_, _ = out.Write(d.raw)
	default:
		_, _ = out.Write(encode(d))
	}
	return 0
}

func parse(args []string) (request, error) {
	q := request{Op: args[0]}
	var words []string
	for i := 1; i < len(args); i++ {
		a := args[i]
		if q.Op != "list" || !strings.HasPrefix(a, "--") {
			words = append(words, a)
			continue
		}
		if a == "--usable" {
			q.Usable = true
			continue
		}
		if a != "--source" && a != "--from" {
			return q, fail("invalid", "unknown option %q; see help", a)
		}
		if i++; i == len(args) {
			return q, fail("invalid", "%s needs a value", a)
		}
		if a == "--source" {
			q.Source = args[i]
		} else if n, err := strconv.Atoi(args[i]); err != nil {
			return q, fail("invalid", "--from needs a number")
		} else {
			q.From = n
		}
	}
	switch q.Op {
	case "list":
		q.Query = strings.Join(words, " ")
	case "read":
		if len(words) != 1 {
			return q, fail("invalid", "read takes one KEY; see help")
		}
		q.Key = words[0]
	case "config":
		if len(words) != 0 {
			return q, fail("invalid", "config takes no arguments")
		}
	default:
		return q, fail("invalid", "unknown command %q; see help", args[0])
	}
	return q, nil
}

func show(out, errOut io.Writer, d Listing) {
	if len(d.Skills) == 0 {
		fmt.Fprintln(out, "no skills")
	}
	for _, s := range d.Skills {
		state := s.Status
		if !s.Valid {
			state = "broken"
		}
		fmt.Fprintf(out, "%-9s %s\n", state, s.Key)
		if s.Description != "" {
			fmt.Fprintln(out, "          "+s.Description)
		}
		for _, p := range s.Problems {
			where := ""
			if p.Line > 0 {
				where = fmt.Sprintf("line %d: ", p.Line)
			}
			fmt.Fprintf(out, "          ! %s%s\n", where, p.Message)
		}
	}
	if d.Next > 0 {
		fmt.Fprintf(out, "-- %d in all; continue with --from %d\n", d.Total, d.Next)
	}
	for _, s := range d.Sources {
		if s.Problem != "" {
			fmt.Fprintf(errOut, "skills: source %s: %s\n", s.Name, s.Problem)
		}
	}
	if d.Unknown != "" {
		fmt.Fprintln(errOut, "skills:", d.Unknown)
	}
}
