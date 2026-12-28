package fl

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

// Has reports whether a bus is there at all.
func (b *Bus) Has() bool { return b.sock != "" }

func (b *Bus) do(method, path string, body any, v any) error {
	if b.sock == "" {
		return fail(exitConfig, "no module bus: run through kombinat with the modules.call and events.read grants (config/core.toml: modules.grants = [\"fleet:*\"])")
	}
	var rd io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return err
		}
		rd = bytes.NewReader(raw)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, method, "http://bus"+path, rd)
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
	if err := json.NewDecoder(io.LimitReader(res.Body, 32<<20)).Decode(&doc); err != nil {
		return fmt.Errorf("module bus: bad answer: %w", err)
	}
	if !doc.OK {
		if res.StatusCode == http.StatusForbidden {
			return fail(exitConfig, "module bus: %s", doc.Error)
		}
		if res.StatusCode == http.StatusNotFound {
			return fail(exitNotFound, "module bus: %s", doc.Error)
		}
		return fmt.Errorf("module bus: %s", doc.Error)
	}
	if v != nil {
		return json.Unmarshal(doc.Data, v)
	}
	return nil
}

// Emit records one fleet.* event. Failing to record is returned to the
// caller, who prints it; the action itself already happened.
func (b *Bus) Emit(action, subject, summary string, payload map[string]any) error {
	ev := map[string]any{"action": "fleet." + action, "subject": subject, "summary": summary, "payload": payload}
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

func (e *RunError) Error() string {
	return fmt.Sprintf("%s exited %d: %s", e.Module, e.Code, e.Msg)
}

// RunCLI runs another module's cli entrypoint with args and returns its
// stdout. A non-zero exit is a *RunError carrying the module's stderr.
func (b *Bus) RunCLI(module string, args []string) (string, error) {
	var res struct {
		Status   string `json:"status"`
		ExitCode int    `json:"exit_code"`
		Stdout   string `json:"stdout"`
		Stderr   string `json:"stderr"`
		Error    string `json:"error"`
	}
	if err := b.do(http.MethodPost, "/modules/"+module+"/run", map[string]any{"entrypoint": "cli", "args": args}, &res); err != nil {
		return "", err
	}
	if res.ExitCode != 0 || res.Error != "" {
		msg := strings.TrimSpace(res.Stderr)
		if msg == "" {
			msg = res.Error
		}
		return res.Stdout, &RunError{Module: module, Code: res.ExitCode, Msg: lastLine(msg)}
	}
	return res.Stdout, nil
}

func lastLine(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.LastIndexByte(s, '\n'); i >= 0 {
		s = s[i+1:]
	}
	if len(s) > 400 {
		s = s[:400]
	}
	return s
}

// Event is one log entry as the bus returns it.
type Event struct {
	ID      int64          `json:"id"`
	TS      time.Time      `json:"ts"`
	Actor   string         `json:"actor"`
	Action  string         `json:"action"`
	Subject string         `json:"subject"`
	Payload map[string]any `json:"payload"`
}

// EventsSince pages the log backwards over action (a prefix like "worker")
// until an event older than since, or max events were read. Newest first.
func (b *Bus) EventsSince(action string, since time.Time, max int) ([]Event, bool, error) {
	var all []Event
	before := int64(0)
	for len(all) < max {
		q := url.Values{"action": {action}, "limit": {"1000"}}
		if before > 0 {
			q.Set("before", fmt.Sprint(before))
		}
		var page []Event
		if err := b.do(http.MethodGet, "/events?"+q.Encode(), nil, &page); err != nil {
			return nil, false, err
		}
		// A page is the newest events below before, oldest first.
		for i := len(page) - 1; i >= 0; i-- {
			e := page[i]
			if e.TS.Before(since) {
				return all, false, nil
			}
			all = append(all, e)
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
