package as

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
	"strconv"
	"strings"
	"time"
)

// bus runs other modules over KOMBINAT_BUS.
type bus struct{ client *http.Client }

func newBus() *bus {
	sock := os.Getenv("KOMBINAT_BUS")
	if sock == "" {
		return nil
	}
	return &bus{&http.Client{Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", sock)
	}}}}
}

func (b *bus) do(ctx context.Context, method, path string, body, v any) error {
	var rd io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return err
		}
		rd = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, "http://bus"+path, rd)
	if err != nil {
		return err
	}
	res, err := b.client.Do(req)
	if err != nil {
		return fmt.Errorf("no answer in time")
	}
	defer res.Body.Close()
	var doc struct {
		OK    bool            `json:"ok"`
		Data  json.RawMessage `json:"data"`
		Error string          `json:"error"`
	}
	if err := json.NewDecoder(io.LimitReader(res.Body, 16<<20)).Decode(&doc); err != nil {
		return fmt.Errorf("a broken answer from the module bus")
	}
	if !doc.OK {
		return errors.New(doc.Error)
	}
	if v != nil {
		return json.Unmarshal(doc.Data, v)
	}
	return nil
}

// refusal is another module's run that ended with an exit code of its own.
type refusal struct {
	module string
	code   int
	msg    string
}

func (r *refusal) Error() string { return r.module + ": " + r.msg }

func (b *bus) run(ctx context.Context, module string, req map[string]any) (string, int, string, error) {
	ctx, cancel := context.WithTimeout(ctx, 35*time.Second) // the core ends a run after 30
	defer cancel()
	var res struct {
		ExitCode int    `json:"exit_code"`
		Stdout   string `json:"stdout"`
		Stderr   string `json:"stderr"`
		Error    string `json:"error"`
	}
	if err := b.do(ctx, http.MethodPost, "/modules/"+module+"/run", req, &res); err != nil {
		return "", 0, "", fmt.Errorf("%s: %w", module, err)
	}
	if res.Error != "" {
		return "", 0, "", fmt.Errorf("%s: %s", module, res.Error)
	}
	return res.Stdout, res.ExitCode, res.Stderr, nil
}

// cli runs a module's command line with --json and reads its answer into v.
func (b *bus) cli(ctx context.Context, v any, module, stdin string, args ...string) error {
	out, code, errOut, err := b.run(ctx, module, map[string]any{"entrypoint": "cli", "args": append([]string{"--json"}, args...), "stdin": stdin})
	if err != nil {
		return err
	}
	if code != 0 {
		msg := strings.TrimSpace(errOut)
		msg = strings.TrimPrefix(msg[strings.LastIndexByte(msg, '\n')+1:], module+": ")
		return &refusal{module, code, msg}
	}
	if v == nil {
		return nil
	}
	if s, ok := v.(*string); ok {
		*s = out
		return nil
	}
	if err := json.Unmarshal([]byte(out), v); err != nil {
		return fmt.Errorf("%s: its answer is not the expected JSON", module)
	}
	return nil
}

// api sends one JSON request to a module's api entrypoint.
func (b *bus) api(ctx context.Context, v any, module string, req map[string]any) error {
	stdin, err := json.Marshal(req)
	if err != nil {
		return err
	}
	out, code, _, err := b.run(ctx, module, map[string]any{"entrypoint": "api", "stdin": string(stdin)})
	if err != nil {
		return err
	}
	var doc struct {
		OK    bool            `json:"ok"`
		Data  json.RawMessage `json:"data"`
		Error struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal([]byte(out), &doc); err != nil {
		return fmt.Errorf("%s: its answer is not the expected JSON", module)
	}
	if !doc.OK {
		return &refusal{module, code, doc.Error.Message}
	}
	if v == nil {
		return nil
	}
	return json.Unmarshal(doc.Data, v)
}

// running lists the modules by whether they run now.
func (b *bus) running(ctx context.Context) (on, off []string, err error) {
	var got []struct {
		Name   string `json:"name"`
		Status string `json:"status"`
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if err := b.do(ctx, http.MethodGet, "/modules", nil, &got); err != nil {
		return nil, nil, err
	}
	for _, m := range got {
		if m.Status == "running" {
			on = append(on, m.Name)
		} else {
			off = append(off, m.Name)
		}
	}
	return on, off, nil
}

// news waits up to 10 seconds for an event of a worker job past the event id after.
// Reading the log writes nothing into it, unlike asking the worker again and again.
func (b *bus) news(ctx context.Context, job, after int64) (int64, error) {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	q := url.Values{"subject": {"job/" + strconv.FormatInt(job, 10)}, "after": {strconv.FormatInt(after, 10)}, "wait": {"10"}, "limit": {"50"}}
	var got []struct {
		ID int64 `json:"id"`
	}
	if err := b.do(ctx, http.MethodGet, "/events?"+q.Encode(), nil, &got); err != nil {
		return after, err
	}
	for _, e := range got {
		after = max(after, e.ID)
	}
	return after, nil
}

type event struct {
	Action  string         `json:"action"`
	Subject string         `json:"subject"`
	Summary string         `json:"summary"`
	Payload map[string]any `json:"payload"`
}

func newEvent(action, talk, summary string, payload map[string]any) event {
	payload["conversation"] = talk
	return event{"assistant." + action, "conversation/" + talk, summary, payload}
}

// emit records an event of a single run through its events file. No event holds a sentence, an answer or a title.
func emit(e event) {
	name := os.Getenv("KOMBINAT_EVENTS")
	if name == "" {
		return
	}
	raw, err := json.Marshal(e)
	if err != nil {
		return
	}
	f, err := os.OpenFile(name, os.O_WRONLY|os.O_APPEND, 0)
	if err != nil {
		return
	}
	defer f.Close()
	_, _ = f.Write(append(raw, '\n'))
}

// tell is emit for the engine, which has no events file.
func (b *bus) tell(e event) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = b.do(ctx, http.MethodPost, "/events", e, nil)
}
