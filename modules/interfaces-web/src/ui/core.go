package main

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
	"sync"
	"time"
)

// moduleName is this module's name in the mesh.
const moduleName = "interfaces-web"

// core is the client of the core API. It reads the live address and the token
// on every call, so a restarted core or a rotated token needs no restart here.
type core struct {
	root string
	http *http.Client

	mu      sync.Mutex
	checked time.Time
	state   error
}

var (
	errOffline  = errors.New("the core is not running")
	errDisabled = errors.New("the interfaces-web module is not running")
)

func newCore(root string) *core {
	return &core{root: root, http: &http.Client{
		// Runs may last up to the core's own limit, which is at most one hour.
		Timeout:       time.Hour + time.Minute,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
}

// token prefers the interface's own token, so the log names the actor "web".
func (c *core) token() (string, error) {
	for _, name := range []string{"token-web", "api_token"} {
		b, err := os.ReadFile(filepath.Join(c.root, "secrets", name))
		if err == nil {
			return strings.TrimSpace(string(b)), nil
		}
		if !errors.Is(err, os.ErrNotExist) {
			return "", err
		}
	}
	return "", errOffline
}

// do sends one request to the core; a missing or dead core is errOffline.
func (c *core) do(ctx context.Context, method, path string, body []byte) (*http.Response, error) {
	var rt struct {
		Port int `json:"port"`
	}
	b, err := os.ReadFile(filepath.Join(c.root, "var", "run", "api.json"))
	if err != nil || json.Unmarshal(b, &rt) != nil || rt.Port < 1 || rt.Port > 65535 {
		return nil, errOffline
	}
	tok, err := c.token()
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, method, "http://127.0.0.1:"+strconv.Itoa(rt.Port)+path, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+tok)
	if method != http.MethodGet {
		req.Header.Set("Content-Type", "application/json")
	}
	res, err := c.http.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, errOffline
	}
	return res, nil
}

// get decodes the data of one GET answer into v.
func (c *core) get(ctx context.Context, path string, v any) error {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	res, err := c.do(ctx, http.MethodGet, path, nil)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return fmt.Errorf("core answered %d for %s", res.StatusCode, path)
	}
	return json.NewDecoder(io.LimitReader(res.Body, 16<<20)).Decode(&struct {
		Data any `json:"data"`
	}{v})
}

// running reports nil while the core is up and this module runs. The answer is
// kept for two seconds, so a lifecycle change reaches the browser at once.
func (c *core) running(ctx context.Context) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if time.Since(c.checked) < 2*time.Second {
		return c.state
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	res, err := c.do(ctx, http.MethodGet, "/api/modules/"+moduleName, nil)
	switch {
	case err != nil:
		c.state = errOffline
	default:
		res.Body.Close()
		c.state = nil
		if res.StatusCode == http.StatusNotFound {
			c.state = errDisabled
		} else if res.StatusCode != http.StatusOK {
			c.state = fmt.Errorf("the core answered %d; check the API token and restart the core after changing it", res.StatusCode)
		}
	}
	c.checked = time.Now()
	return c.state
}

// event logs one action of this module; losing it never stops the action.
func (c *core) event(ctx context.Context, action, summary string) {
	b, _ := json.Marshal(map[string]any{"action": moduleName + "." + action, "subject": moduleName, "summary": summary})
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	res, err := c.do(ctx, http.MethodPost, "/api/events", b)
	if err != nil {
		fmt.Fprintf(os.Stderr, "interfaces-web: event %s not logged: %v\n", action, err)
		return
	}
	res.Body.Close()
}
