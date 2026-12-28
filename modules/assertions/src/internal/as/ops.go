package as

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"unicode"
)

// request is one call; every op uses the fields it names in MODULE.md.
type request struct {
	Op     string          `json:"op"`
	Name   string          `json:"name"`
	Assert json.RawMessage `json:"assert"`
	Dir    string          `json:"dir"`
}

const maxRequest = 64 << 10

func handle(q request, log io.Writer) (any, error) {
	if !slices.Contains([]string{"check", "list", "config"}, q.Op) {
		return nil, fail("invalid", "op must be one of check, list, config")
	}
	c, err := loadConfig()
	if err != nil {
		return nil, err
	}
	switch q.Op {
	case "config":
		if !c.human() {
			return nil, fail("forbidden", "only the human reads the config: it holds commands")
		}
		return c, nil
	case "list":
		return c.list(), nil
	}
	a, err := c.choose(q)
	if err != nil {
		return nil, err
	}
	if q.Dir != "" && !filepath.IsAbs(q.Dir) {
		return nil, fail("invalid", "dir must be an absolute path")
	}
	r := c.run(a, q.Dir)
	if err := emit(r); err != nil {
		fmt.Fprintln(log, "assertions: event:", err)
	}
	return r, nil
}

// choose answers the assertion a request is about, if this caller may ask it.
func (c Config) choose(q request) (Assertion, error) {
	var a Assertion
	if (q.Name == "") == (len(q.Assert) == 0) {
		return a, fail("invalid", "check needs name or assert, one of them")
	}
	if q.Name != "" {
		i := slices.IndexFunc(c.Assertions, func(x Assertion) bool { return x.Name == q.Name })
		if i < 0 {
			return a, fail("not_found", "no assertion of that name in the config")
		}
		if a = c.Assertions[i]; a.Kind == "command" && !c.trusted() {
			return a, fail("forbidden", "only the human and gates.step_actors run a command")
		}
		return a, nil
	}
	if !c.trusted() {
		return a, fail("forbidden", "only the human and gates.step_actors declare an assertion; others check a named one")
	}
	if err := strict(q.Assert, &a); err != nil {
		return a, fail("invalid", "assert: %v", err)
	}
	if a.Kind == "command" || a.Command != nil || a.Seconds != 0 {
		return a, fail("forbidden", "a command is named by the human in the config, never declared in a request")
	}
	if a.Name != "" || a.Dir != "" {
		return a, fail("invalid", "name and dir do not belong into assert: they stand beside it")
	}
	return a, a.check()
}

type entry struct {
	Name     string     `json:"name"`
	Kind     string     `json:"kind"`
	NeedsDir bool       `json:"needs_dir"`
	Full     *Assertion `json:"assertion,omitempty"` // for the human only
}

func (c Config) list() any {
	all := []entry{}
	for i := range c.Assertions {
		a := &c.Assertions[i]
		if a.empty() {
			continue
		}
		e := entry{Name: a.Name, Kind: a.Kind, NeedsDir: a.Dir == "" && a.Kind != "port"}
		if c.human() {
			e.Full = a
		}
		all = append(all, e)
	}
	return map[string]any{"assertions": all}
}

// emit records what was asked and what came of it, without paths or patterns.
func emit(r Result) error {
	file := os.Getenv("KOMBINAT_EVENTS")
	if file == "" {
		return nil
	}
	what := r.Name
	if what == "" {
		what = r.Kind
	}
	raw, err := json.Marshal(map[string]any{"action": "assertions.checked", "subject": "assertion/" + what, "summary": "Assertion " + what + ": " + r.Verdict,
		"payload": map[string]any{"name": r.Name, "kind": r.Kind, "verdict": r.Verdict, "took_ms": r.TookMS}})
	if err != nil {
		return err
	}
	f, err := os.OpenFile(file, os.O_WRONLY|os.O_APPEND, 0)
	if err != nil {
		return err
	}
	defer f.Close()
	_, err = f.Write(append(raw, '\n'))
	return err
}

// printable is one line without control and format characters.
func printable(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
			return ' '
		}
		return r
	}, strings.ToValidUTF8(s, "?"))
}

func document(op string, data any, err error) ([]byte, int) {
	out, code := map[string]any{"ok": err == nil, "op": op}, 0
	if err != nil {
		out["error"] = map[string]string{"code": codeOf(err), "message": printable(err.Error())}
		code = exitCodes[codeOf(err)]
	} else {
		out["data"] = data
	}
	var b strings.Builder
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(out)
	return []byte(b.String()), code
}

// API answers one JSON request with one JSON document.
func API(in io.Reader, out, errOut io.Writer) int {
	var q request
	raw, err := io.ReadAll(io.LimitReader(in, maxRequest+1))
	if err == nil && len(raw) > maxRequest {
		err = fail("invalid", "a request is at most %d KiB", maxRequest>>10)
	}
	if err == nil {
		if bad := strict(raw, &q); bad != nil {
			err = fail("invalid", "the api entrypoint reads one JSON request on stdin, for example {\"op\":\"list\"}: %v", bad)
		}
	}
	var data any
	if err == nil {
		data, err = handle(q, errOut)
	}
	doc, code := document(q.Op, data, err)
	_, _ = out.Write(doc)
	return code
}

const help = `assertions — checks a statement about this computer with plain code: true, false or unknown

  check NAME [--dir DIR]     a named assertion of the config
  check JSON [--dir DIR]     one declared here, for example '{"kind": "file", "path": "go.mod", "matches": "^module "}'
  list                       the named assertions
  config                     the merged config as JSON (human only)

  Kinds: file (path, matches), json (path), git (clean, since), port (port); "not": true asks for the opposite.
  A command runs only when the config names it.
  --json before the command prints the api entrypoint's JSON document.
  Exit codes: 0 true, 8 false, 9 unknown; 1 internal, 2 invalid, 3 not found, 5 config, 7 forbidden.
  With --json a verdict of any kind exits 0: read data.verdict.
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
		data, err = handle(q, errOut)
	}
	doc, code := document(q.Op, data, err)
	if asJSON {
		_, _ = out.Write(doc)
		return code
	}
	if err != nil {
		fmt.Fprintln(errOut, "assertions:", printable(err.Error()))
		return code
	}
	switch v := data.(type) {
	case Result:
		fmt.Fprintf(out, "%s: %s\n", v.Verdict, v.Evidence)
		return map[string]int{True: 0, False: 8, Unknown: 9}[v.Verdict]
	case Config:
		raw, _ := json.Marshal(v)
		fmt.Fprintln(out, string(raw))
	default:
		raw, _ := json.MarshalIndent(v, "", "  ")
		fmt.Fprintln(out, string(raw))
	}
	return 0
}

func parse(args []string) (request, error) {
	q := request{Op: args[0]}
	rest := args[1:]
	if q.Op != "check" {
		if len(rest) > 0 {
			return q, fail("invalid", "%s takes no arguments; see help", printable(q.Op))
		}
		return q, nil
	}
	if len(rest) != 1 && (len(rest) != 3 || rest[1] != "--dir") {
		return q, fail("invalid", "check NAME|JSON [--dir DIR]; see help")
	}
	if len(rest) == 3 {
		q.Dir = rest[2]
	}
	if strings.HasPrefix(strings.TrimSpace(rest[0]), "{") {
		q.Assert = json.RawMessage(rest[0])
	} else {
		q.Name = rest[0]
	}
	return q, nil
}
