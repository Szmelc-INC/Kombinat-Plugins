package dc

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

// bus talks to the core over KOMBINAT_BUS.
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

// refused is a missing grant.
type refused struct{ msg string }

func (e refused) Error() string { return e.msg }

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
			return refused{"module bus: " + doc.Error}
		}
		return errors.New("module bus: " + doc.Error)
	}
	if v != nil {
		return json.Unmarshal(doc.Data, v)
	}
	return nil
}

type event struct {
	ID      int64          `json:"id"`
	TS      time.Time      `json:"ts"`
	Actor   string         `json:"actor"`
	Action  string         `json:"action"`
	Subject string         `json:"subject"`
	Summary string         `json:"summary"`
	Payload map[string]any `json:"payload"`
}

// latest is the newest event's id, 0 in an empty log.
func (b *bus) latest(ctx context.Context) (int64, error) {
	var got []event
	if err := b.do(ctx, http.MethodGet, "/events?limit=1", nil, &got); err != nil || len(got) == 0 {
		return 0, err
	}
	return got[len(got)-1].ID, nil
}

// after waits up to 25 s for events past id, oldest first.
func (b *bus) after(ctx context.Context, id int64) ([]event, error) {
	q := url.Values{"after": {strconv.FormatInt(id, 10)}, "wait": {"25"}, "limit": {"100"}}
	var got []event
	err := b.do(ctx, http.MethodGet, "/events?"+q.Encode(), nil, &got)
	return got, err
}

// moduleError is a refusal by another module's api entrypoint.
type moduleError struct{ Module, Code, Message string }

func (e moduleError) Error() string { return fmt.Sprintf("%s: %s (%s)", e.Module, e.Message, e.Code) }

// call runs another module's api entrypoint with one JSON request.
func (b *bus) call(ctx context.Context, module string, req map[string]any, v any) error {
	stdin, err := json.Marshal(req)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	var res struct {
		Status   string `json:"status"`
		ExitCode int    `json:"exit_code"`
		Stdout   string `json:"stdout"`
	}
	if err := b.do(ctx, http.MethodPost, "/modules/"+module+"/run", map[string]any{"entrypoint": "api", "stdin": string(stdin)}, &res); err != nil {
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
		return fmt.Errorf("%s: no answer (%s, exit %d)", module, res.Status, res.ExitCode)
	}
	if !doc.OK {
		return moduleError{module, doc.Error.Code, doc.Error.Message}
	}
	if v != nil {
		return json.Unmarshal(doc.Data, v)
	}
	return nil
}

type moduleState struct {
	Name   string `json:"name"`
	Status string `json:"status"`
}

func (b *bus) modules(ctx context.Context) ([]moduleState, error) {
	var got []moduleState
	err := b.do(ctx, http.MethodGet, "/modules", nil, &got)
	return got, err
}

func (b *bus) emit(ctx context.Context, action, subject, summary string, payload map[string]any) error {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	return b.do(ctx, http.MethodPost, "/events", map[string]any{"action": "discord." + action, "subject": subject, "summary": summary, "payload": payload}, nil)
}

// ---- what the bot asks of other modules ---------------------------------------------------

type approval struct {
	ID        int64  `json:"id"`
	Tier      string `json:"tier"`
	Title     string `json:"title"`
	Detail    string `json:"detail"`
	Subject   string `json:"subject"`
	Requester string `json:"requester"`
	Digest    string `json:"digest"`
	State     string `json:"state"`
}

func (b *bus) approvals(ctx context.Context, limit int) (list []approval, pending int, err error) {
	var out struct {
		Requests []approval `json:"requests"`
		Pending  int        `json:"pending"`
	}
	err = b.call(ctx, "approvals", map[string]any{"op": "list", "state": "pending", "limit": limit}, &out)
	return out.Requests, out.Pending, err
}

func (b *bus) approval(ctx context.Context, id int64) (approval, error) {
	var out struct {
		Request approval `json:"request"`
	}
	err := b.call(ctx, "approvals", map[string]any{"op": "show", "id": id}, &out)
	return out.Request, err
}

// stamp approves or rejects exactly the text behind digest, for the Discord user who pressed.
func (b *bus) stamp(ctx context.Context, op string, id int64, digest, user, reason string) error {
	req := map[string]any{"op": op, "id": id, "by": "discord", "user": user, "digest": digest}
	if reason != "" {
		req["reason"] = reason
	}
	return b.call(ctx, "approvals", req, nil)
}

type task struct {
	ID     int64  `json:"id"`
	Title  string `json:"title"`
	Status string `json:"status"`
}

func (b *bus) tasks(ctx context.Context, status string) ([]task, error) {
	req := map[string]any{"op": "list"}
	if status != "" {
		req["status"] = status
	}
	var out struct {
		Tasks []task `json:"tasks"`
	}
	err := b.call(ctx, "tasks", req, &out)
	return out.Tasks, err
}

func (b *bus) taskTitle(ctx context.Context, id int64) string {
	var out struct {
		Task task `json:"task"`
	}
	if b.call(ctx, "tasks", map[string]any{"op": "show", "id": id}, &out) != nil {
		return ""
	}
	return out.Task.Title
}

func (b *bus) addTask(ctx context.Context, title, status string) (task, error) {
	var out struct {
		Task task `json:"task"`
	}
	err := b.call(ctx, "tasks", map[string]any{"op": "add", "title": strings.TrimSpace(title), "status": status}, &out)
	return out.Task, err
}
