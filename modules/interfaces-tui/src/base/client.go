package base

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// Errors a human can act on.
var (
	ErrOffline  = errors.New("the core is not running")
	ErrDisabled = errors.New("the " + Name + " module is not running (kombinat module enable " + Name + ")")
	ErrToken    = errors.New("the core refused the API token; restart the core after changing secrets/")
)

// Client talks to the core API. It reads the live port and the token on every
// call, so a restarted core or a rotated token needs no restart here.
type Client struct {
	Root string
	http *http.Client
}

// NewClient makes a client for a Kombinat root.
func NewClient(root string) *Client {
	return &Client{Root: root, http: &http.Client{
		Timeout:       time.Hour + time.Minute, // runs may last up to the core's own limit
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
}

// token prefers the interface's own token, so the log names the actor "tui".
func (c *Client) token() (string, error) {
	for _, name := range []string{"token-tui", "api_token"} {
		b, err := os.ReadFile(filepath.Join(c.Root, "secrets", name))
		if err == nil {
			return strings.TrimSpace(string(b)), nil
		}
		if !errors.Is(err, os.ErrNotExist) {
			return "", err
		}
	}
	return "", ErrOffline
}

// Call sends one request and decodes the answer's data into out (nil: ignored).
func (c *Client) Call(ctx context.Context, method, path string, body, out any) error {
	var rt struct {
		Port int `json:"port"`
	}
	b, err := os.ReadFile(filepath.Join(c.Root, "var", "run", "api.json"))
	if err != nil || json.Unmarshal(b, &rt) != nil || rt.Port < 1 || rt.Port > 65535 {
		return ErrOffline
	}
	tok, err := c.token()
	if err != nil {
		return err
	}
	var payload io.Reader
	if method != http.MethodGet {
		j, err := json.Marshal(body)
		if err != nil {
			return err
		}
		payload = bytes.NewReader(j)
	}
	req, err := http.NewRequestWithContext(ctx, method, "http://127.0.0.1:"+strconv.Itoa(rt.Port)+path, payload)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+tok)
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	res, err := c.http.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return ErrOffline
	}
	defer res.Body.Close()
	var doc struct {
		OK    bool            `json:"ok"`
		Data  json.RawMessage `json:"data"`
		Error string          `json:"error"`
	}
	if err := json.NewDecoder(io.LimitReader(res.Body, 32<<20)).Decode(&doc); err != nil {
		return fmt.Errorf("core answered %d without JSON", res.StatusCode)
	}
	if res.StatusCode == http.StatusUnauthorized {
		return ErrToken
	}
	if !doc.OK {
		return errors.New(Line(doc.Error))
	}
	if out == nil || len(doc.Data) == 0 {
		return nil
	}
	return json.Unmarshal(doc.Data, out)
}

func (c *Client) get(path string, out any) error {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	return c.Call(ctx, http.MethodGet, path, nil, out)
}

// Module is one row of GET /api/modules.
type Module struct {
	Name     string `json:"name"`
	Status   string `json:"status"`
	Manifest struct {
		DisplayName string   `json:"display_name"`
		Version     string   `json:"version"`
		Description string   `json:"description"`
		Depends     []string `json:"depends"`
		Provides    struct {
			API    []string `json:"api"`
			Events []string `json:"events"`
		} `json:"provides"`
	} `json:"manifest"`
	Entrypoints map[string]struct {
		Lang string `json:"lang"`
		Path string `json:"path"`
	} `json:"entrypoints"`
	Problems []string `json:"problems"`
}

// Event is one log entry.
type Event struct {
	ID      int64          `json:"id"`
	TS      time.Time      `json:"ts"`
	Actor   string         `json:"actor"`
	Action  string         `json:"action"`
	Subject string         `json:"subject"`
	Summary string         `json:"summary"`
	Payload map[string]any `json:"payload"`
}

// Failed reports whether the entry records a failure.
func (e Event) Failed() bool {
	if e.Action == "core.module.run" {
		code, _ := e.Payload["exit_code"].(float64)
		status, _ := e.Payload["status"].(string)
		return code != 0 || (status != "" && status != "ok")
	}
	return e.Action == "core.module.invalid"
}

// Task is one row of the tasks module.
type Task struct {
	ID       int64           `json:"id"`
	Title    string          `json:"title"`
	Status   string          `json:"status"`
	Priority int             `json:"priority"`
	Owner    string          `json:"owner"`
	Comments int             `json:"comments"`
	Body     json.RawMessage `json:"body"`
	Updated  string          `json:"updated_at"`
}

// Comment is one comment of a task with its replies.
type Comment struct {
	ID      int64     `json:"id"`
	Author  string    `json:"author"`
	Text    string    `json:"text"`
	Created string    `json:"created_at"`
	Replies []Comment `json:"replies"`
}

// TaskDoc is a task with its thread.
type TaskDoc struct {
	Task     Task      `json:"task"`
	Children []Task    `json:"children"`
	Comments []Comment `json:"comments"`
}

// Approval is one request of the approvals module.
type Approval struct {
	ID        int64  `json:"id"`
	Tier      string `json:"tier"`
	Title     string `json:"title"`
	Detail    string `json:"detail"`
	Subject   string `json:"subject"`
	Requester string `json:"requester"`
	Digest    string `json:"digest"`
	State     string `json:"state"`
	Created   string `json:"created_at"`
}

// Stamp is one decision about a request.
type Stamp struct {
	Verdict string `json:"verdict"`
	By      string `json:"by"`
	Reason  string `json:"reason"`
	Created string `json:"created_at"`
}

// ApprovalDoc is a request with its stamps.
type ApprovalDoc struct {
	Request Approval `json:"request"`
	Stamps  []Stamp  `json:"stamps"`
}

// Run is the result of one module run.
type Run struct {
	Status   string `json:"status"`
	ExitCode int    `json:"exit_code"`
	Duration int64  `json:"duration_ms"`
	Stdout   string `json:"stdout"`
	Stderr   string `json:"stderr"`
	Error    string `json:"error"`
}

// Modules lists every module.
func (c *Client) Modules() (out []Module, err error) {
	err = c.get("/api/modules", &out)
	return
}

// Events lists entries after an id (0: the newest).
func (c *Client) Events(after int64, limit int) (out []Event, err error) {
	err = c.get(fmt.Sprintf("/api/events?after=%d&limit=%d", after, limit), &out)
	return
}

// Configs is the merged config of the core and all modules.
func (c *Client) Configs() (out json.RawMessage, err error) {
	err = c.get("/api/config", &out)
	return
}

// Lifecycle is enable, disable, start or stop.
func (c *Client) Lifecycle(name, action string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	return c.Call(ctx, http.MethodPost, "/api/modules/"+pathSafe(name)+"/"+action, struct{}{}, nil)
}

// RunModule runs one entrypoint once.
func (c *Client) RunModule(name, entrypoint, stdin string, args []string) (r Run, err error) {
	if args == nil {
		args = []string{}
	}
	body := map[string]any{"entrypoint": entrypoint, "args": args, "stdin": stdin}
	err = c.Call(context.Background(), http.MethodPost, "/api/modules/"+pathSafe(name)+"/run", body, &r)
	return
}

// API sends one JSON request to a module's api entrypoint and decodes its data.
func (c *Client) API(name string, req map[string]any, out any) error {
	b, err := json.Marshal(req)
	if err != nil {
		return err
	}
	r, err := c.RunModule(name, "api", string(b), nil)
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
	if json.Unmarshal([]byte(r.Stdout), &doc) != nil {
		return fmt.Errorf("%s: %s, exit %d %s", name, Line(r.Status), r.ExitCode, Line(r.Stderr+" "+r.Error))
	}
	if !doc.OK {
		return fmt.Errorf("%s: %s", name, Line(doc.Error.Message))
	}
	if out == nil {
		return nil
	}
	return json.Unmarshal(doc.Data, out)
}

// Log writes one event of this module; losing it never stops the action.
func (c *Client) Log(action, summary string) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = c.Call(ctx, http.MethodPost, "/api/events", map[string]any{"action": Name + "." + action, "subject": Name, "summary": summary}, nil)
}

// Ready checks that the core is up and this module runs, and returns its config.
func (c *Client) Ready() (Config, error) {
	mods, err := c.Modules()
	if err != nil {
		return Defaults(), err
	}
	if !Running(mods, Name) {
		return Defaults(), ErrDisabled
	}
	raw, err := c.Configs()
	if err != nil {
		return Defaults(), err
	}
	var all struct {
		Modules map[string]json.RawMessage `json:"modules"`
	}
	if err := json.Unmarshal(raw, &all); err != nil {
		return Defaults(), err
	}
	return ParseConfig(all.Modules[Name])
}

// Running reports whether a module runs.
func Running(mods []Module, name string) bool {
	for _, m := range mods {
		if m.Name == name {
			return m.Status == "running"
		}
	}
	return false
}

// Docs reads a module's MODULE.md as data, from the modules directory of the core config.
func (c *Client) Docs(name string) (string, error) {
	raw, err := c.Configs()
	if err != nil {
		return "", err
	}
	var all struct {
		Core struct {
			Modules struct {
				Dir string `json:"dir"`
			} `json:"modules"`
		} `json:"core"`
	}
	if err := json.Unmarshal(raw, &all); err != nil {
		return "", err
	}
	dir := all.Core.Modules.Dir
	if !filepath.IsAbs(dir) {
		dir = filepath.Join(c.Root, dir)
	}
	b, err := os.ReadFile(filepath.Join(dir, pathSafe(name), "MODULE.md"))
	return string(b), err
}

// pathSafe keeps only the letters of a module name, so it can never leave its path segment.
func pathSafe(name string) string {
	return strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '-' {
			return r
		}
		return -1
	}, name)
}
