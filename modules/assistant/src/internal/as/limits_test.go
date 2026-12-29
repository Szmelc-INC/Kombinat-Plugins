package as

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestLimitWords(t *testing.T) {
	c, err := loadConfig()
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 29, 10, 0, 0, 0, time.Local)
	today, later := now.Add(5*time.Hour+45*time.Minute), now.Add(47*time.Hour)
	raw := "the adapter exited with code 1: You've hit your session limit"
	for _, x := range []struct {
		w        work
		pl, en   string
		notLimit bool
	}{
		{w: work{Limit: true, LimitUntil: stamp(today)}, pl: "Odnowi się o 15:45.", en: "It resets at 15:45."},
		{w: work{Limit: true, LimitUntil: stamp(later)}, pl: "Odnowi się 31.12 o 09:00.", en: "It resets on Dec 31 at 09:00."},
		{w: work{Limit: true}, pl: "Spróbuj później.", en: "Try again later."},
		{w: work{Attempts: []attempt{{JobState: "failed"}, {JobState: "limited", LimitUntil: stamp(today)}}}, pl: "o 15:45.", en: "at 15:45."},
		{w: work{Attempts: []attempt{{JobState: "limited", LimitUntil: stamp(today), LimitGuess: true}}}, pl: "Spróbuj później.", en: "Try again later."},
		{w: work{Error: "boom"}, notLimit: true},
	} {
		p := x.w.fault(raw)
		if x.notLimit {
			p = x.w.fault(x.w.Error)
			if p.key != "agent" {
				t.Errorf("%+v: %v", x.w, p)
			}
			continue
		}
		pl, en := p.say(&c, "pl", now), p.say(&c, "en", now)
		if !strings.HasPrefix(pl, "Limit użycia modelu się skończył.") || !strings.Contains(pl, x.pl) || !strings.Contains(en, x.en) || strings.Contains(pl+en, "adapter") {
			t.Errorf("%+v: %q, %q", x.w, pl, en)
		}
	}
	for _, s := range []string{raw, "You've hit your weekly limit", "Claude AI usage limit reached", "the adapter exited with code 1: You're out of extra usage"} {
		if (work{}).fault(s).key != "limit" { // a worker that does not say it itself
			t.Errorf("%q is a limit", s)
		}
	}
	p := pool{State: "out", Cooldown: &today}
	if p.until() != stamp(today) || (pool{State: "out"}).until() != "" {
		t.Errorf("pool: %s", p.until())
	}
}

// replies is a module bus that answers MODULE WORD from a table and keeps what was asked.
func replies(t *testing.T, answers map[string]string) (*bus, *[]string) {
	t.Helper()
	asked := &[]string{}
	srv := httptest.NewServer(http.HandlerFunc(func(res http.ResponseWriter, req *http.Request) {
		say := func(v any) { _ = json.NewEncoder(res).Encode(map[string]any{"ok": true, "data": v}) }
		if req.URL.Path == "/modules" {
			say([]any{map[string]any{"name": "dispatcher", "status": "running"}})
			return
		}
		module := strings.Split(req.URL.Path, "/")[2]
		var run struct {
			Args  []string `json:"args"`
			Stdin string   `json:"stdin"`
		}
		_ = json.NewDecoder(req.Body).Decode(&run)
		if len(run.Args) < 2 { // the api of a module
			say(map[string]any{"exit_code": 0, "stdout": `{"ok":true,"data":` + answers[module] + `}`})
			return
		}
		*asked = append(*asked, module+" "+strings.Join(run.Args[1:], " ")+" <"+run.Stdin)
		out := answers[module+" "+run.Args[1]]
		if out == "" {
			out = "{}"
		}
		say(map[string]any{"exit_code": 0, "stdout": out})
	}))
	t.Cleanup(srv.Close)
	return &bus{&http.Client{Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "tcp", srv.Listener.Addr().String())
	}}}}, asked
}

// A task for whoever can goes to the dispatcher, which repeats it after a limit; a named agent gets it at the worker.
func TestSendTask(t *testing.T) {
	c, err := loadConfig()
	if err != nil {
		t.Fatal(err)
	}
	answers := map[string]string{
		"tasks":              `{"task":{"id":7,"title":"Paint the fence","status":"planned","body":{"summary":"Green"}}}`,
		"dispatcher pick":    `{"pick":{"agent":"brain"}}`,
		"dispatcher list":    `[{"id":1,"task":"8","status":"waiting"}]`,
		"dispatcher enqueue": `{"id":4,"status":"sent","state":"queued","agent":"brain","job":12}`,
		"worker enqueue":     `{"id":13,"state":"queued"}`,
		"fleet show":         `{"name":"brain","tier":"read","access":"read","found":true,"shares_prompts":false}`,
	}
	b, asked := replies(t, answers)
	d := &desk{cfg: c, bus: b, on: []string{"dispatcher", "worker"}}
	send := func(args string) (*plan, string) {
		t.Helper()
		p, err := planSend(context.Background(), d, "en", json.RawMessage(args))
		if err != nil {
			t.Fatal(err)
		}
		*asked = nil
		done, err := p.do(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		return p, done
	}
	p, done := send(`{"id":7,"agent":"auto"}`)
	if !strings.Contains(p.details, "Agent: brain") || !strings.Contains(p.details, "another agent") || !strings.Contains(done, "12") {
		t.Errorf("auto: %s; %s", p.details, done)
	}
	if got := strings.Join(*asked, "\n"); !strings.HasPrefix(got, "dispatcher enqueue auto --stdin --task 7 ") || !strings.Contains(got, "--needs none") || !strings.Contains(got, "# Task\nPaint the fence\n\n# Description\nGreen") {
		t.Errorf("auto went as %s", got)
	}
	// another agent may be free by the time of the confirmation: that is no change of what was agreed
	if send(`{"id":7,"agent":"auto","look":true}`); !strings.Contains(strings.Join(*asked, "\n"), "--role research --needs read") {
		t.Errorf("look does not ask for an agent that reads: %q", *asked)
	}
	answers["dispatcher pick"] = `{"pick":{"agent":"other"}}`
	if again, _ := send(`{"id":7,"agent":"auto"}`); again.seen != p.seen || jsonOf(again.args) != jsonOf(p.args) {
		t.Error("the plan changed with the dispatcher's pick")
	}
	answers["dispatcher enqueue"] = `{"id":4,"status":"waiting","state":"queued"}`
	if _, done := send(`{"id":7}`); !strings.Contains(done, "by itself") {
		t.Errorf("waiting: %s", done)
	}
	if _, done := send(`{"id":7,"agent":"brain"}`); !strings.Contains(done, "13") || !strings.HasPrefix((*asked)[0], "worker enqueue brain --task 7") {
		t.Errorf("a named agent: %s, %v", done, *asked)
	}
	answers["fleet show"] = `{"name":"looker","tier":"read","access":"look","found":true,"shares_prompts":false}`
	if p, _ := send(`{"id":7,"agent":"looker"}`); !strings.Contains(p.details, "reads the web") || strings.Contains(p.details, "in words") {
		t.Errorf("a reader: %s", p.details)
	}
	answers["dispatcher list"] = `[{"id":1,"task":"7","status":"waiting"}]`
	if _, err := planSend(context.Background(), d, "en", json.RawMessage(`{"id":7}`)); err == nil {
		t.Error("a task that waits at the dispatcher was given out twice")
	}
	// a cap the human set is not the provider's limit
	e := &engine{cfg: c, bus: b}
	answers["worker status"] = `{"workers":["w"]}`
	answers["fleet show"] = `{"name":"brain","tier":"read","access":"read","found":true,"shares_prompts":false,"pool":"claude"}`
	for meter, want := range map[string]problem{
		`{"pools":[{"pool":"claude","state":"out","why":"5 of 5 jobs in the last hour"}]}`:                                    {"cap", "5 of 5 jobs in the last hour"},
		`{"pools":[{"pool":"claude","state":"out","why":"a job hit a usage limit","cooldown_until":"2026-12-29T15:45:00Z"}]}`: {"limit", "2026-12-29T15:45:00Z"},
	} {
		answers["fleet meter"] = meter
		if _, err := e.ready(context.Background(), &desk{cfg: c, bus: b}, false); err != want {
			t.Errorf("%s: %v", meter, err)
		}
	}
	// the assistant itself needs an agent without tools
	answers["fleet show"] = `{"name":"looker","tier":"read","access":"look","found":true}`
	if _, err := e.ready(context.Background(), &desk{cfg: c, bus: b}, false); err == nil || !strings.Contains(err.Error(), "without tools") {
		t.Errorf("a reader as the assistant's agent: %v", err)
	}
}
