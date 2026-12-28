package wk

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
	"sync"
	"time"
)

// Bus talks to the core over KOMBINAT_BUS (DECISIONS.md 35). Without one,
// events go to KOMBINAT_EVENTS (a one-shot run) or nowhere (standalone).
type Bus struct {
	sock   string
	events string
	client *http.Client
	mu     sync.Mutex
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

type busDoc struct {
	OK    bool            `json:"ok"`
	Data  json.RawMessage `json:"data"`
	Error string          `json:"error"`
}

func (b *Bus) do(ctx context.Context, method, path string, body any, v any) (int, error) {
	if b.sock == "" {
		return 0, fail(exitConfig, "no module bus: run through kombinat with the modules.call grant (config/core.toml: modules.grants = [\"worker:modules.call\"])")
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
		return 0, fmt.Errorf("module bus: %w", err)
	}
	defer res.Body.Close()
	var doc busDoc
	if err := json.NewDecoder(io.LimitReader(res.Body, 16<<20)).Decode(&doc); err != nil {
		return res.StatusCode, fmt.Errorf("module bus: bad answer: %w", err)
	}
	if !doc.OK {
		if res.StatusCode == http.StatusForbidden {
			return res.StatusCode, fail(exitConfig, "module bus: %s", doc.Error)
		}
		return res.StatusCode, fmt.Errorf("module bus: %s", doc.Error)
	}
	if v != nil {
		return res.StatusCode, json.Unmarshal(doc.Data, v)
	}
	return res.StatusCode, nil
}

// Emit records one worker.* event. Failing to record never stops the work;
// the error is returned for the caller to print.
func (b *Bus) Emit(action, subject, summary string, payload map[string]any) error {
	ev := map[string]any{"action": "worker." + action, "subject": subject, "summary": summary, "payload": payload}
	if b.events != "" {
		line, err := json.Marshal(ev)
		if err != nil {
			return err
		}
		b.mu.Lock()
		defer b.mu.Unlock()
		f, err := os.OpenFile(b.events, os.O_APPEND|os.O_WRONLY, 0)
		if err != nil {
			return err
		}
		defer f.Close()
		_, err = f.Write(append(line, '\n'))
		return err
	}
	if b.sock == "" {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_, err := b.do(ctx, http.MethodPost, "/events", ev, nil)
	return err
}

// moduleError is a refusal by another module's api entrypoint.
type moduleError struct {
	Module, Code, Message string
	Exit                  int
}

func (e *moduleError) Error() string {
	return fmt.Sprintf("%s: %s (%s)", e.Module, e.Message, e.Code)
}

// Call runs another module's api entrypoint with one JSON request and decodes
// its data into v.
func (b *Bus) Call(module string, req map[string]any, v any) error {
	stdin, err := json.Marshal(req)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	var res struct {
		Status   string `json:"status"`
		ExitCode int    `json:"exit_code"`
		Stdout   string `json:"stdout"`
		Stderr   string `json:"stderr"`
		Error    string `json:"error"`
	}
	if _, err := b.do(ctx, http.MethodPost, "/modules/"+module+"/run", map[string]any{"entrypoint": "api", "stdin": string(stdin)}, &res); err != nil {
		return err
	}
	var doc struct {
		OK    bool            `json:"ok"`
		Data  json.RawMessage `json:"data"`
		Error struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal([]byte(res.Stdout), &doc); err != nil {
		why := res.Error
		if why == "" {
			why = firstLine(res.Stderr)
		}
		return fmt.Errorf("%s: no answer (%s, exit %d): %s", module, res.Status, res.ExitCode, why)
	}
	if !doc.OK {
		return &moduleError{Module: module, Code: doc.Error.Code, Message: doc.Error.Message, Exit: res.ExitCode}
	}
	if v != nil {
		return json.Unmarshal(doc.Data, v)
	}
	return nil
}

// ---- approvals ------------------------------------------------------------------

type approval struct {
	ID     int64  `json:"id"`
	Tier   string `json:"tier"`
	State  string `json:"state"`
	Digest string `json:"digest"`
}

func (b *Bus) approvalRequest(tier, title, detail, subject, requester string) (approval, error) {
	var out struct {
		Request approval `json:"request"`
	}
	err := b.Call("approvals", map[string]any{"op": "request", "tier": tier, "title": title, "detail": detail, "subject": subject, "requester": requester}, &out)
	return out.Request, err
}

func (b *Bus) approvalStates(requester string) (map[int64]string, error) {
	var out struct {
		Requests []approval `json:"requests"`
	}
	if err := b.Call("approvals", map[string]any{"op": "list", "requester": requester, "limit": 1000}, &out); err != nil {
		return nil, err
	}
	m := map[int64]string{}
	for _, r := range out.Requests {
		m[r.ID] = r.State
	}
	return m, nil
}

func (b *Bus) approvalClaim(id int64, tier, digest, by string) error {
	return b.Call("approvals", map[string]any{"op": "claim", "id": id, "tier": tier, "digest": digest, "by": by}, nil)
}

func (b *Bus) approvalWithdraw(id int64, by, reason string) error {
	return b.Call("approvals", map[string]any{"op": "withdraw", "id": id, "by": by, "reason": reason}, nil)
}

// ---- tasks ----------------------------------------------------------------------

type task struct {
	ID     int64          `json:"id"`
	Title  string         `json:"title"`
	Status string         `json:"status"`
	Body   map[string]any `json:"body"`
}

func (b *Bus) taskShow(id int64) (task, error) {
	var out struct {
		Task task `json:"task"`
	}
	err := b.Call("tasks", map[string]any{"op": "show", "id": id}, &out)
	return out.Task, err
}

func (b *Bus) taskStatus(id int64, status, owner string) error {
	req := map[string]any{"op": "update", "id": id, "status": status}
	if owner != "" {
		req["owner"] = owner
	}
	return b.Call("tasks", req, nil)
}

// ---- waking on stamps ----------------------------------------------------------------

// watchStamps long-polls the log for approvals.* events and signals wake on
// each batch. It returns when ctx ends or the bus refuses reads.
func (b *Bus) watchStamps(ctx context.Context, wake chan<- struct{}, logf func(string, ...any)) {
	var after int64
	var latest []struct {
		ID int64 `json:"id"`
	}
	if _, err := b.do(ctx, http.MethodGet, "/events?action=approvals&limit=1", nil, &latest); err != nil {
		var f failure
		if !errors.As(err, &f) {
			logf("stamp watch: %v", err)
		}
		return
	}
	if len(latest) > 0 {
		after = latest[0].ID
	}
	// A stamp that landed before this baseline would wait for the recheck: look once now.
	select {
	case wake <- struct{}{}:
	default:
	}
	for ctx.Err() == nil {
		var got []struct {
			ID int64 `json:"id"`
		}
		q := url.Values{"action": {"approvals"}, "after": {strconv.FormatInt(after, 10)}, "wait": {"25"}, "limit": {"200"}}
		if _, err := b.do(ctx, http.MethodGet, "/events?"+q.Encode(), nil, &got); err != nil {
			if ctx.Err() != nil {
				return
			}
			logf("stamp watch: %v", err)
			select {
			case <-ctx.Done():
				return
			case <-time.After(10 * time.Second):
			}
			continue
		}
		if len(got) > 0 {
			after = got[len(got)-1].ID
			select {
			case wake <- struct{}{}:
			default:
			}
		}
	}
}
