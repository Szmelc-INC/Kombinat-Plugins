package wf

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"
)

// event is one line of the log, and a notice for the human when level is set.
type event struct {
	Action  string         `json:"action"`
	Subject string         `json:"subject"`
	Summary string         `json:"summary"`
	Payload map[string]any `json:"payload"`

	level, title, text string
}

func newEvent(r *Run, what, step, summary string) event {
	p := map[string]any{"run": r.ID, "workflow": r.Definition.Name, "status": r.Status}
	if step != "" {
		p["step"] = step
	}
	return event{Action: "workflows." + what, Subject: "run/" + strconv.FormatInt(r.ID, 10), Summary: line(summary, 300), Payload: p, title: line(r.Title, 150)}
}

// bus talks to the core over KOMBINAT_BUS; client is nil without one.
type bus struct {
	client     *http.Client
	dispatcher string
}

func newBus() *bus {
	sock := os.Getenv("KOMBINAT_BUS")
	if sock == "" {
		return &bus{}
	}
	return &bus{client: &http.Client{Timeout: 40 * time.Second, Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", sock)
	}}}}
}

func (b *bus) do(ctx context.Context, method, path string, body, into any) (int, error) {
	if b.client == nil {
		return 0, fail("config", "no module bus: run through kombinat with the modules.call grant (config/core.local.toml)")
	}
	var rd io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return 0, err
		}
		rd = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, "http://bus"+path, rd)
	if err != nil {
		return 0, err
	}
	res, err := b.client.Do(req)
	if err != nil {
		return 0, err
	}
	defer res.Body.Close()
	var doc struct {
		OK    bool            `json:"ok"`
		Error string          `json:"error"`
		Data  json.RawMessage `json:"data"`
	}
	if err := json.NewDecoder(io.LimitReader(res.Body, 8<<20)).Decode(&doc); err != nil {
		return 0, err
	}
	if !doc.OK {
		return res.StatusCode, fmt.Errorf("module bus: %s", doc.Error)
	}
	if into != nil {
		return res.StatusCode, json.Unmarshal(doc.Data, into)
	}
	return res.StatusCode, nil
}

type result struct {
	Status   string `json:"status"`
	ExitCode int    `json:"exit_code"`
	Stdout   string `json:"stdout"`
	Stderr   string `json:"stderr"`
	Error    string `json:"error"`
}

// errUnknown marks a request whose answer never came: it may have been carried out.
var errUnknown = errors.New("no answer")

func isUnknown(err error) bool { return errors.Is(err, errUnknown) }

// run runs another module's cli. Its refusal is a result, not an error.
func (b *bus) run(ctx context.Context, module string, args []string, stdin string) (result, error) {
	return b.enter(ctx, module, "cli", args, stdin)
}

func (b *bus) enter(ctx context.Context, module, entrypoint string, args []string, stdin string) (result, error) {
	var res result
	req := map[string]any{"entrypoint": entrypoint, "args": args}
	if stdin != "" {
		req["stdin"] = stdin
	}
	code, err := b.do(ctx, http.MethodPost, "/modules/"+module+"/run", req, &res)
	if err != nil {
		if code >= 400 && code < 500 {
			return res, fail("config", "%s cannot be reached: %v", module, err) // refused before anything ran
		}
		return res, fmt.Errorf("%w from %s: %w", errUnknown, module, err)
	}
	if res.ExitCode < 0 || (res.Status != "ok" && res.ExitCode == 0) {
		return res, fmt.Errorf("%w from %s: %s %s", errUnknown, module, res.Status, line(res.Error, 200))
	}
	return res, nil
}

func (r result) refusal(module string) error {
	text := strings.TrimSpace(strings.TrimPrefix(line(r.Stderr, 600), module+":"))
	if text == "" {
		text = "exit " + strconv.Itoa(r.ExitCode)
	}
	return fail("invalid", "%s: %s", module, text)
}

// jobView is what the worker and the dispatcher say about a job.
type jobView struct {
	Module   string    `json:"-"`
	ID       int64     `json:"id"`
	Title    string    `json:"title"`
	State    string    `json:"state"`
	Agent    string    `json:"agent"`
	Job      int64     `json:"job"` // the worker's job behind a dispatch
	Approval int64     `json:"approval"`
	Error    string    `json:"error"`
	Limit    bool      `json:"limit"`       // a usage limit of the agent's service stopped it
	Until    string    `json:"limit_until"` // when that resets, "" = not said
	Messages []message `json:"messages"`
	Unstamp  bool      `json:"stamp_ended"` // cancelled before it started: the approval of its run ended
}

func readJob(module, raw string) (jobView, error) {
	var v jobView
	if err := json.Unmarshal([]byte(raw), &v); err != nil || v.ID < 1 || v.State == "" {
		return v, fmt.Errorf("%w: %s gave no job", errUnknown, module)
	}
	v.Module = module
	return v, nil
}

// enqueue asks for one job. refuse = the module said no for good.
func (b *bus) enqueue(ctx context.Context, module string, args []string, prompt string) (v jobView, refuse bool, err error) {
	if module == "" {
		return v, true, fail("config", "no dispatcher (modules.dispatcher): name the agents of this workflow")
	}
	if prompt == "" {
		return v, true, fail("invalid", "the prompt is empty")
	}
	res, err := b.run(ctx, module, args, prompt)
	if err != nil {
		return v, false, err
	}
	if res.ExitCode == 6 && slices.Contains(args, "--run-stamp") {
		return v, false, fail("uncovered", "%v", res.refusal(module))
	}
	if res.ExitCode != 0 {
		// A full queue is the one refusal that passes by itself.
		return v, !strings.Contains(res.Stderr, "queue.max_active"), res.refusal(module)
	}
	v, err = readJob(module, res.Stdout)
	return v, false, err
}

// verdict is what the assertions module says about one assertion.
type verdict struct {
	Verdict  string `json:"verdict"`
	Evidence string `json:"evidence"`
	Head     string `json:"head"`
}

// assert asks for one verdict. Whatever goes wrong is "unknown": no answer is never a yes.
func (b *bus) assert(ctx context.Context, module, request string) verdict {
	unknown := func(why string) verdict { return verdict{Verdict: "unknown", Evidence: line(why, 600)} }
	if module == "" {
		return unknown("no assertions module (modules.assertions)")
	}
	res, err := b.enter(ctx, module, "api", nil, request)
	if err != nil {
		return unknown(err.Error())
	}
	var doc struct {
		OK    bool    `json:"ok"`
		Data  verdict `json:"data"`
		Error struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal([]byte(res.Stdout), &doc); err != nil {
		return unknown(res.refusal(module).Error())
	}
	if !doc.OK || res.ExitCode != 0 {
		return unknown(module + ": " + doc.Error.Message)
	}
	v := doc.Data
	if v.Verdict != "true" && v.Verdict != "false" {
		v.Verdict = "unknown"
	}
	v.Evidence, v.Head = line(v.Evidence, 600), line(v.Head, 64)
	return v
}

// find looks for a job by the token in its title.
func (b *bus) find(ctx context.Context, j Job) (jobView, bool, error) {
	args := []string{"--json", "list", "--limit", "200"}
	if j.Module == b.dispatcher { // the dispatcher lists only open work unless told
		args = []string{"--json", "list", "--status", "all", "--limit", "150"}
	}
	res, err := b.run(ctx, j.Module, args, "")
	if err != nil {
		return jobView{}, false, err
	}
	if res.ExitCode != 0 {
		return jobView{}, false, res.refusal(j.Module)
	}
	var list []jobView
	if err := json.Unmarshal([]byte(res.Stdout), &list); err != nil {
		return jobView{}, false, fmt.Errorf("%s: the list cannot be read: %w", j.Module, err)
	}
	for _, v := range list {
		if strings.HasPrefix(v.Title, j.Token) {
			v.Module = j.Module
			return v, true, nil
		}
	}
	return jobView{}, false, nil
}

// look answers the state of a job, and the agent's answer once it is done.
func (b *bus) look(ctx context.Context, c Config, j jobView) (jobView, string, error) {
	id := strconv.FormatInt(j.ID, 10)
	res, err := b.run(ctx, j.Module, []string{"--json", "show", id}, "")
	if err != nil {
		return j, "", err
	}
	if res.ExitCode == 3 {
		return j, "", fail("not_found", "job gone")
	}
	if res.ExitCode != 0 {
		return j, "", res.refusal(j.Module)
	}
	v, err := readJob(j.Module, res.Stdout)
	if err != nil {
		return j, "", err
	}
	if j.Module != c.Modules.Worker && v.Job != 0 && slices.Contains([]string{"done", "failed", "cancelled"}, v.State) {
		// The messages lie with the worker's job behind the dispatch; one without them is no error.
		if res, err := b.run(ctx, c.Modules.Worker, []string{"--json", "messages", strconv.FormatInt(v.Job, 10)}, ""); err == nil && res.ExitCode == 0 {
			_ = json.Unmarshal([]byte(res.Stdout), &struct {
				Messages *[]message `json:"messages"`
			}{&v.Messages})
		}
	}
	if v.State != "done" {
		return v, "", nil
	}
	if j.Module != c.Modules.Worker {
		id = strconv.FormatInt(v.Job, 10)
	}
	out, err := b.run(ctx, c.Modules.Worker, []string{"--json", "output", id}, "")
	if err != nil {
		return j, "", err
	}
	if out.ExitCode != 0 {
		return j, "", fail("not_found", "the answer is gone")
	}
	var doc struct {
		Output string `json:"output"`
	}
	if err := json.Unmarshal([]byte(out.Stdout), &doc); err != nil {
		return j, "", err
	}
	return v, doc.Output, nil
}

// cancel takes a job back; true = nothing is left to take back.
func (b *bus) cancel(ctx context.Context, j Job) bool {
	if j.ID == 0 {
		v, found, err := b.find(ctx, j)
		if err != nil {
			return false
		}
		if !found {
			return true
		}
		j.ID = v.ID
	}
	res, err := b.run(ctx, j.Module, []string{"--json", "cancel", strconv.FormatInt(j.ID, 10), "--reason", "the workflow ended"}, "")
	// Gone (3) and ended already (4) are as good as cancelled.
	return err == nil && (res.ExitCode == 0 || res.ExitCode == 3 || res.ExitCode == 4)
}

func (b *bus) emit(ctx context.Context, ev event) error {
	if file := os.Getenv("KOMBINAT_EVENTS"); file != "" {
		raw, err := json.Marshal(ev)
		if err != nil {
			return err
		}
		f, err := os.OpenFile(file, os.O_APPEND|os.O_WRONLY, 0)
		if err != nil {
			return err
		}
		defer f.Close()
		_, err = f.Write(append(raw, '\n'))
		return err
	}
	if b.client == nil {
		return nil
	}
	_, err := b.do(ctx, http.MethodPost, "/events", ev, nil)
	return err
}

func (b *bus) notify(ctx context.Context, module string, ev event) error {
	res, err := b.run(ctx, module, []string{"send", ev.level, ev.title, line(ev.text, 300)}, "")
	if err == nil && res.ExitCode != 0 {
		err = res.refusal(module)
	}
	return err
}

// follow names every worker job that moved, as the log tells it (grant
// events.read), and the approval of a run as its number below zero. Without the
// grant the engine looks every recheck_seconds.
func (b *bus) follow(ctx context.Context, names chan<- int64) {
	after := int64(-1)
	for ctx.Err() == nil {
		q := url.Values{"action": {"worker"}, "limit": {"1"}}
		if after >= 0 {
			q = url.Values{"action": {"worker"}, "after": {strconv.FormatInt(after, 10)}, "limit": {"200"}, "wait": {"25"}}
		}
		var list []struct {
			ID      int64 `json:"id"`
			Payload struct {
				Job      int64 `json:"job"`
				Approval int64 `json:"approval"`
			} `json:"payload"`
		}
		code, err := b.do(ctx, http.MethodGet, "/events?"+q.Encode(), nil, &list)
		if err != nil {
			wait := 15 * time.Second
			if code == http.StatusForbidden {
				return
			}
			select {
			case <-ctx.Done():
			case <-time.After(wait):
			}
			continue
		}
		start := after < 0
		after = max(after, 0)
		for _, ev := range list {
			after = max(after, ev.ID)
			name := ev.Payload.Job
			if name == 0 {
				name = -ev.Payload.Approval
			}
			if !start && name != 0 {
				select {
				case names <- name:
				case <-ctx.Done():
				}
			}
		}
	}
}
