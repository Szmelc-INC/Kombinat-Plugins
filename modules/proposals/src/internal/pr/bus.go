package pr

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
)

// Bus talks to the core over KOMBINAT_BUS (DECISIONS.md 35). Without one,
// events go to KOMBINAT_EVENTS (a one-shot run) or nowhere (standalone).
type Bus struct {
	sock   string
	events string
	client *http.Client
}

func NewBus() *Bus {
	b := &Bus{sock: os.Getenv("KOMBINAT_BUS"), events: os.Getenv("KOMBINAT_EVENTS")}
	if b.sock != "" {
		b.client = &http.Client{Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", b.sock)
		}}}
	}
	return b
}

// Has reports whether there is a bus at all.
func (b *Bus) Has() bool { return b.sock != "" }

func (b *Bus) do(method, path string, body any, v any) error {
	if b.sock == "" {
		return fail(exitConfig, "no module bus: run through kombinat with the grants (config/core.toml: modules.grants = [\"proposals:*\"])")
	}
	var rd io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return err
		}
		rd = bytes.NewReader(raw)
	}
	req, err := http.NewRequest(method, "http://bus"+path, rd)
	if err != nil {
		return err
	}
	res, err := b.client.Do(req)
	if err != nil {
		return fmt.Errorf("module bus: %w", err)
	}
	defer res.Body.Close()
	var doc struct {
		OK    bool            `json:"ok"`
		Data  json.RawMessage `json:"data"`
		Error string          `json:"error"`
	}
	if err := json.NewDecoder(io.LimitReader(res.Body, 16<<20)).Decode(&doc); err != nil {
		return fmt.Errorf("module bus: bad answer: %w", err)
	}
	if !doc.OK {
		if res.StatusCode == http.StatusForbidden {
			return fail(exitConfig, "module bus: %s", doc.Error)
		}
		return fmt.Errorf("module bus: %s", doc.Error)
	}
	if v != nil {
		return json.Unmarshal(doc.Data, v)
	}
	return nil
}

// Emit records one proposals.* event.
func (b *Bus) Emit(e event) error {
	ev := map[string]any{"action": "proposals." + e.Action, "subject": e.Subject, "summary": e.Summary, "payload": e.Payload}
	if b.events != "" {
		line, err := json.Marshal(ev)
		if err != nil {
			return err
		}
		f, err := os.OpenFile(b.events, os.O_WRONLY|os.O_APPEND, 0)
		if err != nil {
			return err
		}
		defer f.Close()
		_, err = f.Write(append(line, '\n'))
		return err
	}
	if b.sock != "" {
		return b.do(http.MethodPost, "/events", ev, nil)
	}
	return nil
}

// RunError is another module's cli run that exited non-zero.
type RunError struct {
	Module string
	Code   int
	Msg    string
}

func (e *RunError) Error() string { return fmt.Sprintf("%s exited %d: %s", e.Module, e.Code, e.Msg) }

// RunCLI runs another module's cli entrypoint with args and stdin and returns
// its stdout. A non-zero exit is a *RunError carrying the module's stderr.
func (b *Bus) RunCLI(module string, args []string, stdin string) (string, error) {
	var res struct {
		ExitCode int    `json:"exit_code"`
		Stdout   string `json:"stdout"`
		Stderr   string `json:"stderr"`
		Error    string `json:"error"`
	}
	req := map[string]any{"entrypoint": "cli", "args": args}
	if stdin != "" {
		req["stdin"] = stdin
	}
	if err := b.do(http.MethodPost, "/modules/"+module+"/run", req, &res); err != nil {
		return "", err
	}
	if res.ExitCode != 0 || res.Error != "" {
		msg := strings.TrimSpace(res.Stderr)
		if msg == "" {
			msg = res.Error
		}
		if i := strings.LastIndexByte(msg, '\n'); i >= 0 {
			msg = msg[i+1:]
		}
		return res.Stdout, &RunError{Module: module, Code: res.ExitCode, Msg: short(msg, 400)}
	}
	return res.Stdout, nil
}

// CallJSON runs a module's cli with --json and decodes its stdout into v.
func (b *Bus) CallJSON(module string, v any, args ...string) error {
	out, err := b.RunCLI(module, append([]string{"--json"}, args...), "")
	if err != nil {
		return err
	}
	if err := json.Unmarshal([]byte(out), v); err != nil {
		return fmt.Errorf("%s: bad JSON answer: %v", module, err)
	}
	return nil
}

// LogEvent is one log entry as the bus returns it.
type LogEvent struct {
	ID      int64     `json:"id"`
	TS      time.Time `json:"ts"`
	Actor   string    `json:"actor"`
	Action  string    `json:"action"`
	Subject string    `json:"subject"`
	Summary string    `json:"summary"`
}

// EventsSince pages the log backwards until an event older than since, or max
// events were read. Newest first; the flag says the window was cut.
func (b *Bus) EventsSince(since time.Time, max int) ([]LogEvent, bool, error) {
	var all []LogEvent
	before := int64(0)
	for len(all) < max {
		q := url.Values{"limit": {"1000"}}
		if before > 0 {
			q.Set("before", fmt.Sprint(before))
		}
		var page []LogEvent
		if err := b.do(http.MethodGet, "/events?"+q.Encode(), nil, &page); err != nil {
			return nil, false, err
		}
		for i := len(page) - 1; i >= 0; i-- {
			if page[i].TS.Before(since) {
				return all, false, nil
			}
			all = append(all, page[i])
			if len(all) >= max {
				return all, true, nil
			}
		}
		if len(page) < 1000 {
			return all, false, nil
		}
		before = page[0].ID
	}
	return all, true, nil
}

// ModuleInfo is one module as the bus lists it.
type ModuleInfo struct {
	Name    string `json:"name"`
	Version string `json:"version"`
	Status  string `json:"status"`
}

func (b *Bus) Modules() ([]ModuleInfo, error) {
	var out []ModuleInfo
	return out, b.do(http.MethodGet, "/modules", nil, &out)
}
