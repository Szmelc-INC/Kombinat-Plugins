package as

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
)

// world is a module bus whose modules answer with texts that begin with SECRET wherever a conversation, a note, the
// journal or the result of work could stand. asked names what was read, as MODULE WORDS.
type world struct {
	mu    sync.Mutex
	asked []string
}

func (w *world) bus(t *testing.T) *bus {
	t.Helper()
	answers := map[string]string{
		"tasks list":       `{"tasks":[{"id":7,"title":"Paint the fence","status":"planned"}]}`,
		"tasks show":       `{"task":{"id":7,"title":"Paint the fence","body":{"prompt":"SECRET order"}},"comments":[{"text":"SECRET comment"}]}`,
		"worker list":      `[{"id":7,"agent":"brain","title":"SECRET prompt","state":"failed","error":"SECRET error"}]`,
		"worker show":      `{"id":7,"agent":"brain","title":"SECRET prompt","state":"done"}`,
		"worker output":    `{"output":"SECRET result"}`,
		"approvals list":   `{"requests":[{"id":3,"tier":"exec","title":"SECRET request","requester":"cli"}]}`,
		"proposals list":   `[{"id":4,"title":"Sort the photos","summary":"SECRET summary","status":"new"}]`,
		"schedule status":  `{"mode":"plan"}`,
		"schedule list":    `[{"id":5,"title":"Sort the photos","status":"held","reason":"SECRET reason"}]`,
		"workflows list":   `{"runs":[{"id":6,"title":"Tidy","status":"failed","error":"SECRET report"}]}`,
		"fleet agents":     `{"agents":[{"name":"brain","tier":"read"}]}`,
		"fleet meter":      `{"pools":[{"pool":"claude","state":"ok"}]}`,
		"sessions list":    `{"sessions":[{"id":"abcdefgh","status":"waiting","title":"SECRET talk","last_prompt":"SECRET words"}]}`,
		"sessions history": `{"sessions":[{"id":"abcdefgh","title":"SECRET talk"}]}`,
		"sessions page":    `{"entries":[{"kind":"user","text":"SECRET words"}]}`,
		"memory5 query":    `[{"text":"SECRET note"}]`,
		"control doctor":   `{"ok":true,"checks":["disk"]}`,
	}
	srv := httptest.NewServer(http.HandlerFunc(func(res http.ResponseWriter, req *http.Request) {
		say := func(v any) { _ = json.NewEncoder(res).Encode(map[string]any{"ok": true, "data": v}) }
		if req.URL.Path == "/events" {
			w.note("log")
			say([]any{map[string]any{"id": 1, "action": "x.y", "summary": "SECRET event"}})
			return
		}
		if req.URL.Path == "/modules" {
			var on []any
			for _, m := range []string{"tasks", "worker", "approvals", "proposals", "schedule", "workflows", "fleet", "sessions", "memory5", "control", "evaluations", "skills", "coop"} {
				on = append(on, map[string]any{"name": m, "status": "running"})
			}
			say(on)
			return
		}
		module := strings.Split(req.URL.Path, "/")[2]
		var run struct {
			Args  []string `json:"args"`
			Stdin string   `json:"stdin"`
		}
		_ = json.NewDecoder(req.Body).Decode(&run)
		word, api := "", len(run.Args) == 0
		if api {
			var q struct {
				Op string `json:"op"`
			}
			_ = json.Unmarshal([]byte(run.Stdin), &q)
			word = q.Op
		} else {
			word = run.Args[1] // after --json
		}
		w.note(module + " " + word)
		out, ok := answers[module+" "+word]
		if !ok {
			out = `{}`
		}
		if api {
			out = `{"ok":true,"data":` + out + `}`
		}
		say(map[string]any{"exit_code": 0, "stdout": out})
	}))
	t.Cleanup(srv.Close)
	return &bus{&http.Client{Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "tcp", srv.Listener.Addr().String())
	}}}}
}

func (w *world) note(what string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.asked = append(w.asked, what)
}

var everything = []lookup{
	{What: "task", ID: json.RawMessage(`7`)}, {What: "job", ID: json.RawMessage(`7`)}, {What: "request", ID: json.RawMessage(`3`)}, {What: "proposal", ID: json.RawMessage(`4`)},
	{What: "workflow", ID: json.RawMessage(`6`)}, {What: "evaluation", ID: json.RawMessage(`7`)}, {What: "evaluations"}, {What: "conversations"},
	{What: "conversation", ID: json.RawMessage(`"abcdefghij"`)}, {What: "memory", Q: "x"}, {What: "log"}, {What: "skills"}, {What: "friends"},
}

// What the human sees at the computer never gets into the prompt of a sentence from Discord.
func TestRemotePrompt(t *testing.T) {
	c := config(t)
	c.Prompt.MaxBytes = 60000
	for _, by := range []string{"web", "module:voice", "module:discord"} {
		w := &world{}
		talk := &Talk{Name: "discord:42", Turns: []*Turn{
			{ID: "t1", By: "web", State: turnDone, Text: "SECRET question", Answer: "SECRET answer", Actions: []*Action{{Title: "SECRET action", State: actDone}}},
			{ID: "t2", By: "module:discord", State: turnDone, Text: "SECRET from before the lists", Answer: "x"},
			{ID: "t3", By: "module:discord", Remote: true, State: turnDone, Text: "How are you?", Answer: "Fine."},
		}}
		x := &Turn{ID: "t4", By: by, Text: "What came of 7 and what do we talk about?", Locale: "en"}
		talk.Turns = append(talk.Turns, x)
		d := &desk{cfg: *c, bus: w.bus(t), remote: c.remote(x)}
		f := d.gather(context.Background(), x.Text)
		found := ""
		for part := range slices.Chunk(everything, maxLooks) {
			found += d.look(context.Background(), part, 9000)
		}
		p, err := prompt(c, talk, x, f, found)
		if err != nil {
			t.Fatal(err)
		}
		for _, need := range []string{"Paint the fence", "Sort the photos", "How are you?"} {
			if !strings.Contains(p, need) {
				t.Errorf("%s: no %q in the prompt", by, need)
			}
		}
		if by != "module:discord" {
			for _, need := range []string{"SECRET talk", "SECRET words", "SECRET note", "SECRET result", "SECRET event", "SECRET answer"} {
				if !strings.Contains(p, need) {
					t.Errorf("%s misses %q", by, need)
				}
			}
			continue
		}
		if i := strings.Index(p, "SECRET"); i >= 0 {
			t.Errorf("a forbidden text is in the prompt: %.80s", p[i:])
		}
		if n := strings.Count(found, "cannot be looked up"); n != len(everything) {
			t.Errorf("%d of %d lookups refused: %s", n, len(everything), found)
		}
		for _, a := range w.asked {
			if strings.HasPrefix(a, "sessions") || slices.Contains([]string{"log", "memory5 query", "worker output", "worker show", "tasks show"}, a) {
				t.Errorf("%s was read", a)
			}
		}
		if !slices.Equal(f.looks, []string{"health"}) {
			t.Errorf("offered to look up: %v", f.looks)
		}
	}
	// The human's own list still counts, and may open more.
	c.Remote.Look, c.Look.Allow = []string{"health", "task"}, []string{"task"}
	d := &desk{cfg: *c, on: []string{"tasks", "control"}, remote: true}
	if got := d.readable(); !slices.Equal(got, []string{"task"}) {
		t.Errorf("readable: %v", got)
	}
}

// The jobs of this module hold whole conversations: nobody looks one up.
func TestOwnJobs(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(res http.ResponseWriter, _ *http.Request) {
		_, _ = fmt.Fprintf(res, `{"ok":true,"data":{"stdout":%q}}`, `{"id":1,"title":"`+jobTitle+`t1","output":"SECRET"}`)
	}))
	defer srv.Close()
	b := &bus{&http.Client{Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "tcp", srv.Listener.Addr().String())
	}}}}
	d := &desk{cfg: *config(t), bus: b, on: []string{"worker"}}
	if out := d.look(context.Background(), []lookup{{What: "job", ID: json.RawMessage(`1`)}}, 5000); strings.Contains(out, "SECRET") || !strings.Contains(out, "error") {
		t.Error(out)
	}
}

// A remote actor knows its own conversations, and of them what it asked itself.
func TestRemoteTalks(t *testing.T) {
	t.Setenv("KOMBINAT_DATA", t.TempDir())
	s, err := openStore()
	if err != nil {
		t.Fatal(err)
	}
	s.beat()
	say := func(who, name string) string {
		t.Helper()
		t.Setenv("KOMBINAT_ACTOR", who)
		v, err := handle(request{Op: "say", Conversation: name, Text: "SECRET of " + who})
		if err != nil {
			t.Fatal(err)
		}
		id := v.(map[string]any)["turn"].(string)
		if err := s.update(key(name), func(k *Talk) error {
			x := k.turn(id)
			x.State = turnDone
			x.Actions = []*Action{{ID: newID("a", name), State: actProposed, Risk: riskLow, Expires: "2999-01-01T00:00:00Z"}}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		return id
	}
	web, mine, other := say("web", "web:main"), say("module:discord", "discord:42"), say("web", "discord:42")
	act := func(name, id string) string {
		k, err := s.load(key(name))
		if err != nil {
			t.Fatal(err)
		}
		return k.turn(id).Actions[0].ID
	}
	t.Setenv("KOMBINAT_ACTOR", "module:discord")
	for _, q := range []request{
		{Op: "say", Conversation: "web:main", Text: "x"}, {Op: "say", Conversation: "discordia", Text: "x"}, {Op: "history", Conversation: "web:main"}, {Op: "forget", Conversation: "web:main"},
		{Op: "turn", Turn: web}, {Op: "turn", Turn: other}, {Op: "reject", Action: act("web:main", web)}, {Op: "reject", Action: act("discord:42", other)},
	} {
		if v, err := handle(q); codeOf(err) != "forbidden" || v != nil {
			t.Errorf("%+v: %v %v", q, v, err)
		}
	}
	for _, q := range []request{{Op: "talks"}, {Op: "history", Conversation: "discord:42"}, {Op: "turn", Turn: mine}} {
		v, err := handle(q)
		if out := jsonOf(v); err != nil || strings.Contains(out, "of web") || strings.Contains(out, "web:main") {
			t.Errorf("%s: %s %v", q.Op, out, err)
		}
	}
	if _, err := handle(request{Op: "reject", Action: act("discord:42", mine)}); err != nil {
		t.Error(err)
	}
	k, _ := s.load(key("discord:42"))
	if !k.turn(mine).Remote || k.turn(other).Remote {
		t.Error("a sentence is not marked by where it came from")
	}
	t.Setenv("KOMBINAT_ACTOR", "web")
	if v, err := handle(request{Op: "history", Conversation: "discord:42"}); err != nil || !strings.Contains(jsonOf(v), "of module:discord") {
		t.Errorf("the human does not see it: %v", err)
	}
}
