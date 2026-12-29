package as

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
)

var lookRe = regexp.MustCompile(`^(?:[1-9][0-9]{0,8}|[A-Za-z0-9][A-Za-z0-9_-]{7,79})$`)

// maxLooks is how many things one turn may look up.
const maxLooks = 4

// lookup is one thing the model wants to read before it answers.
type lookup struct {
	What string          `json:"what"`
	ID   json.RawMessage `json:"id"`
	Q    string          `json:"q"`
}

// id is the number or the text of a lookup's id.
func (l lookup) id() string { return strings.Trim(string(l.ID), `"`) }

// look is one entry of the closed list of things that can be read. None of them changes anything.
type look struct {
	args, help string
	module     func(c *Config) string // "" is the core itself
	id         bool
	read       func(d *desk, ctx context.Context, l lookup) (string, error)
}

var looks = map[string]look{
	"task": {`{"id": 7}`, "a task with its text and comments", func(c *Config) string { return c.Modules.Tasks }, true, func(d *desk, ctx context.Context, l lookup) (string, error) {
		return d.apiText(ctx, d.cfg.Modules.Tasks, map[string]any{"op": "show", "id": json.RawMessage(l.id())})
	}},
	"job": {`{"id": 7}`, "an agent's job with its answer", func(c *Config) string { return c.Modules.Worker }, true, func(d *desk, ctx context.Context, l lookup) (string, error) {
		var j job
		if err := d.bus.cli(ctx, &j, d.cfg.Modules.Worker, "", "show", l.id()); err != nil {
			return "", err
		}
		if strings.HasPrefix(j.Title, jobTitle) {
			return "", errors.New("that job answers a sentence to you")
		}
		var out struct {
			Output string `json:"output"`
		}
		_ = d.bus.cli(ctx, &out, d.cfg.Modules.Worker, "", "output", l.id()) // a job that never ran has none
		return jsonOf(j) + "\n" + out.Output, nil
	}},
	"request": {`{"id": 7}`, "a request for the human's stamp, whole", func(c *Config) string { return c.Modules.Approvals }, true, func(d *desk, ctx context.Context, l lookup) (string, error) {
		return d.apiText(ctx, d.cfg.Modules.Approvals, map[string]any{"op": "show", "id": json.RawMessage(l.id())})
	}},
	"proposal": {`{"id": 7}`, "a proposal with its comments", func(c *Config) string { return c.Modules.Proposals }, true, func(d *desk, ctx context.Context, l lookup) (string, error) {
		var got json.RawMessage
		err := d.bus.cli(ctx, &got, d.cfg.Modules.Proposals, "", "show", l.id())
		return string(got), err
	}},
	"workflow": {`{"id": 7}`, "a workflow's run with its steps and reports", func(c *Config) string { return c.Modules.Workflows }, true, func(d *desk, ctx context.Context, l lookup) (string, error) {
		return d.apiText(ctx, d.cfg.Modules.Workflows, map[string]any{"op": "get", "id": json.RawMessage(l.id())})
	}},
	"evaluation": {`{"id": 7}`, "how the job with this number was judged, and why", func(c *Config) string { return c.Modules.Evaluations }, true, func(d *desk, ctx context.Context, l lookup) (string, error) {
		return d.apiText(ctx, d.cfg.Modules.Evaluations, map[string]any{"op": "show", "job": json.RawMessage(l.id())})
	}},
	"evaluations": {`{}`, "the last judged jobs", func(c *Config) string { return c.Modules.Evaluations }, false, func(d *desk, ctx context.Context, _ lookup) (string, error) {
		return d.apiText(ctx, d.cfg.Modules.Evaluations, map[string]any{"op": "list"})
	}},
	"conversations": {`{"q": "words"}`, "the human's past conversations with coding agents (Claude Code and others); q may be left out", func(c *Config) string { return c.Modules.Sessions }, false, (*desk).talks},
	"conversation":  {`{"id": "ID"}`, "the last messages of one of those conversations; IDs are in the state or come from conversations", func(c *Config) string { return c.Modules.Sessions }, true, (*desk).talk},
	"memory": {`{"q": "words"}`, "a search in the human's indexed notes, files, wiki, journal and Kombinat's documentation", func(c *Config) string { return c.Modules.Memory }, false, func(d *desk, ctx context.Context, l lookup) (string, error) {
		var got json.RawMessage
		err := d.bus.cli(ctx, &got, d.cfg.Modules.Memory, "", "query", "--limit", "8", "--", l.Q)
		return string(got), err
	}},
	"log":    {`{"q": "words"}`, "the newest events of Kombinat's log; q may be left out", nil, false, (*desk).events},
	"skills": {`{"q": "words"}`, "the agents' skills; q may be left out", func(c *Config) string { return c.Modules.Skills }, false, (*desk).skills},
	"friends": {`{}`, "connected Kombinats of other people", func(c *Config) string { return c.Modules.Coop }, false, func(d *desk, ctx context.Context, _ lookup) (string, error) {
		return d.apiText(ctx, d.cfg.Modules.Coop, map[string]any{"op": "status"})
	}},
	"health": {`{}`, "whether Kombinat itself is well", func(c *Config) string { return c.Modules.Control }, false, func(d *desk, ctx context.Context, _ lookup) (string, error) {
		return d.apiText(ctx, d.cfg.Modules.Control, map[string]any{"op": "doctor"})
	}},
}

func lookNames() []string { return slices.Sorted(maps.Keys(looks)) }

func (d *desk) apiText(ctx context.Context, module string, req map[string]any) (string, error) {
	var got json.RawMessage
	err := d.bus.api(ctx, &got, module, req)
	return string(got), err
}

// readable are the lookups that would work here now.
func (d *desk) readable() []string {
	var out []string
	for _, k := range lookNames() {
		if slices.Contains(d.cfg.Look.Allow, k) && (!d.remote || slices.Contains(d.cfg.Remote.Look, k)) && (looks[k].module == nil || d.has(looks[k].module(&d.cfg))) {
			out = append(out, k)
		}
	}
	return out
}

// look reads what the model asked for, everything at the same time. The result is data in at most max bytes.
func (d *desk) look(ctx context.Context, want []lookup, max int) string {
	ctx, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()
	want = want[:min(len(want), maxLooks)]
	can := d.readable()
	rows := make([]row, len(want))
	texts := make([]string, len(want))
	var wg sync.WaitGroup
	for i, l := range want {
		rows[i] = row{"what": d.cfg.line(l.What, 40)}.put("id", d.cfg.line(l.id(), 80)).put("q", d.cfg.line(l.Q, 200))
		wg.Go(func() {
			k, known := looks[l.What]
			switch {
			case !known || !slices.Contains(can, l.What):
				rows[i]["error"] = "this cannot be looked up"
			case k.id && (!lookRe.MatchString(l.id()) || (l.What == "conversation") != (len(l.id()) > 9)) || !k.id && len(l.Q) > 300 || l.What == "memory" && strings.TrimSpace(l.Q) == "":
				rows[i]["error"] = "wrong arguments"
			default:
				text, err := k.read(d, ctx, l)
				if err != nil {
					rows[i]["error"] = d.cfg.line(err.Error(), 200)
					return
				}
				texts[i] = text
			}
		})
	}
	wg.Wait()
	for room := max / len(want); ; room = room * 3 / 4 { // escaping makes texts longer
		for i, t := range texts {
			if t != "" {
				rows[i]["found"] = d.cfg.text(t, room)
			}
		}
		if out := jsonOf(rows); len(out) <= max || room < 100 {
			return out
		}
	}
}

type session struct {
	ID      string `json:"id"`
	Status  string `json:"status"`
	Title   string `json:"title"`
	Project string `json:"project"`
	Live    bool   `json:"live"`
	Last    string `json:"last_prompt"`
	Since   string `json:"since"`
}

func (d *desk) sessionRows(ctx context.Context, op, q string, max int) ([]row, error) {
	var doc struct {
		Sessions []session `json:"sessions"`
	}
	if err := d.bus.api(ctx, &doc, d.cfg.Modules.Sessions, map[string]any{"op": op}); err != nil {
		return nil, err
	}
	words := strings.Fields(strings.ToLower(q))
	var rows []row
	for _, s := range doc.Sessions {
		all := strings.ToLower(s.Title + " " + s.Project + " " + s.Last)
		if len(rows) == max || slices.ContainsFunc(words, func(w string) bool { return !strings.Contains(all, w) }) {
			continue
		}
		rows = append(rows, row{"id": d.cfg.line(s.ID, 80), "status": d.cfg.line(s.Status, 40), "title": d.cfg.line(s.Title, 120)}.
			put("project", d.cfg.line(s.Project, 80)).put("since", iso(s.Since)).put("last_prompt", d.cfg.line(s.Last, 160)))
	}
	return rows, nil
}

func (d *desk) talks(ctx context.Context, l lookup) (string, error) {
	rows, err := d.sessionRows(ctx, "history", l.Q, 25)
	return jsonOf(rows), err
}

// talk reads a conversation from its end backwards: what was said, without tools and their results.
func (d *desk) talk(ctx context.Context, l lookup) (string, error) {
	who := map[string]string{"user": "human", "agent": "agent", "summary": "summary of what came before"}
	var said []string
	size := 0
	req := map[string]any{"op": "page", "id": l.id()}
	for range 8 {
		var page struct {
			Entries []struct {
				Kind string `json:"kind"`
				At   string `json:"at"`
				Text string `json:"text"`
			} `json:"entries"`
			Start int64 `json:"start"`
			More  bool  `json:"more"`
		}
		if err := d.bus.api(ctx, &page, d.cfg.Modules.Sessions, req); err != nil {
			if len(said) > 0 {
				break
			}
			return "", err
		}
		for _, e := range slices.Backward(page.Entries) {
			if who[e.Kind] == "" || strings.TrimSpace(e.Text) == "" || size > 6000 {
				continue
			}
			s := fmt.Sprintf("%s %s: %s", iso(e.At), who[e.Kind], d.cfg.line(e.Text, 700))
			said, size = append(said, s), size+len(s)
		}
		if !page.More || size > 6000 {
			break
		}
		req["before"] = page.Start
	}
	return "newest first:\n" + strings.Join(said, "\n"), nil
}

func (d *desk) skills(ctx context.Context, l lookup) (string, error) {
	var doc struct {
		Skills []struct {
			Name        string `json:"name"`
			Status      string `json:"status"`
			Description string `json:"description"`
		} `json:"skills"`
	}
	if err := d.bus.api(ctx, &doc, d.cfg.Modules.Skills, map[string]any{"op": "list"}); err != nil {
		return "", err
	}
	words := strings.Fields(strings.ToLower(l.Q))
	var rows []row
	for _, s := range doc.Skills {
		all := strings.ToLower(s.Name + " " + s.Description)
		if !slices.ContainsFunc(words, func(w string) bool { return !strings.Contains(all, w) }) {
			rows = append(rows, row{"name": d.cfg.line(s.Name, 80), "status": s.Status, "about": d.cfg.line(s.Description, 160)})
		}
	}
	return jsonOf(rows), nil
}

// events reads the newest events: what happened, without payloads. The runs of modules, most of the log, stay out.
func (d *desk) events(ctx context.Context, l lookup) (string, error) {
	q := url.Values{"limit": {"200"}}
	if s := strings.TrimSpace(l.Q); s != "" {
		q.Set("q", s)
	}
	type entry struct {
		ID      int64  `json:"id"`
		At      string `json:"ts"`
		Actor   string `json:"actor"`
		Action  string `json:"action"`
		Summary string `json:"summary"`
	}
	var lines []string
	for range 6 {
		var got []entry
		if err := d.bus.do(ctx, http.MethodGet, "/events?"+q.Encode(), nil, &got); err != nil {
			return "", err
		}
		slices.SortFunc(got, func(a, b entry) int { return cmp.Compare(b.ID, a.ID) })
		for _, e := range got {
			if len(lines) < 50 && e.Action != "core.module.run" && !strings.HasPrefix(e.Action, "assistant.") {
				lines = append(lines, d.cfg.line(iso(e.At)+" "+e.Action+" ("+e.Actor+"): "+e.Summary, 220))
			}
		}
		if len(got) < 200 || len(lines) == 50 {
			break
		}
		q.Set("before", num(got[len(got)-1].ID))
	}
	return "newest first:\n" + strings.Join(lines, "\n"), nil
}
