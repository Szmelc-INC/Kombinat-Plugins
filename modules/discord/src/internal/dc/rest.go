package dc

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"sync"
	"time"
)

const (
	version   = "0.3.0"
	userAgent = "DiscordBot (https://github.com/Szmelc-INC/Kombinat-Plugins, " + version + ")"
	ephemeral = 64
)

// apiError is a refusal by Discord. It never holds the address: the address of an
// interaction carries that interaction's token.
type apiError struct{ Status, Code int }

func (e apiError) Error() string {
	return fmt.Sprintf("Discord answered HTTP %d (code %d)", e.Status, e.Code)
}

// final reports a refusal that repeating cannot change.
func final(err error) bool {
	var e apiError
	return errors.As(err, &e) && e.Status >= 400 && e.Status < 500 && e.Status != http.StatusTooManyRequests
}

func badToken(err error) bool {
	var e apiError
	return errors.As(err, &e) && e.Status == http.StatusUnauthorized
}

// rest is Discord's HTTP API with its rate limits.
type rest struct {
	base, token string
	client      *http.Client

	mu     sync.Mutex
	next   map[string]time.Time // route → when it may be used again
	global time.Time
}

func newREST(base, token string) *rest {
	return &rest{base: base, token: token, next: map[string]time.Time{}, client: &http.Client{
		Timeout:   20 * time.Second,
		Transport: &http.Transport{TLSHandshakeTimeout: 10 * time.Second, IdleConnTimeout: 90 * time.Second, ForceAttemptHTTP2: true},
		// The token never follows a redirect.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
}

// wait sleeps until route may be used.
func (r *rest) wait(ctx context.Context, route string) error {
	for {
		r.mu.Lock()
		at := r.next[route]
		if r.global.After(at) {
			at = r.global
		}
		r.mu.Unlock()
		d := time.Until(at)
		if d <= 0 {
			return ctx.Err()
		}
		if err := sleep(ctx, d); err != nil {
			return err
		}
	}
}

// call sends one request and waits out rate limits. route names the limit it counts against.
func (r *rest) call(ctx context.Context, method, route, path string, body, out any) error {
	for try := 0; ; try++ {
		if err := r.wait(ctx, route); err != nil {
			return err
		}
		err := r.once(ctx, method, route, path, true, body, out)
		var e apiError
		if errors.As(err, &e) && e.Status == http.StatusTooManyRequests && try < 5 {
			continue
		}
		return err
	}
}

func (r *rest) once(ctx context.Context, method, route, path string, auth bool, body, out any) error {
	var rd io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return err
		}
		rd = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, r.base+path, rd)
	if err != nil {
		return errors.New("the request to Discord cannot be built")
	}
	req.Header.Set("User-Agent", userAgent)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if auth {
		req.Header.Set("Authorization", "Bot "+r.token)
	}
	res, err := r.client.Do(req)
	if err != nil {
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err // without the address
		}
		return fmt.Errorf("Discord cannot be reached: %w", err)
	}
	defer res.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(res.Body, 4<<20))
	if err != nil {
		return errors.New("Discord's answer broke off")
	}
	var fault struct {
		Code       int     `json:"code"`
		RetryAfter float64 `json:"retry_after"`
		Global     bool    `json:"global"`
	}
	if res.StatusCode >= 300 {
		_ = json.Unmarshal(raw, &fault)
	}
	r.limits(route, res, fault.RetryAfter, fault.Global)
	if res.StatusCode >= 300 {
		return apiError{res.StatusCode, fault.Code}
	}
	if out != nil && len(raw) > 0 {
		if err := json.Unmarshal(raw, out); err != nil {
			return errors.New("Discord's answer is not JSON")
		}
	}
	return nil
}

func (r *rest) limits(route string, res *http.Response, after float64, global bool) {
	num := func(h string) float64 {
		f, _ := strconv.ParseFloat(res.Header.Get(h), 64)
		return f
	}
	limited := res.StatusCode == http.StatusTooManyRequests
	switch {
	case limited:
		after = max(after, num("Retry-After"), 0.5)
	case res.Header.Get("X-RateLimit-Remaining") == "0":
		after = num("X-RateLimit-Reset-After")
	default:
		return
	}
	at := time.Now().Add(time.Duration(min(after, 86400) * float64(time.Second)))
	r.mu.Lock()
	defer r.mu.Unlock()
	if limited && (global || res.Header.Get("X-RateLimit-Global") == "true") {
		r.global = at
	} else {
		r.next[route] = at
	}
}

func sleep(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// ---- messages ----------------------------------------------------------------------

type field struct {
	Name   string `json:"name"`
	Value  string `json:"value"`
	Inline bool   `json:"inline"`
}

type embed struct {
	Title       string            `json:"title,omitempty"`
	Description string            `json:"description,omitempty"`
	Color       int               `json:"color,omitempty"`
	Fields      []field           `json:"fields,omitempty"`
	Footer      map[string]string `json:"footer,omitempty"`
	Timestamp   string            `json:"timestamp,omitempty"`
}

const (
	btnPrimary = 1
	btnGreen   = 3
	btnRed     = 4
)

type component struct {
	Type       int         `json:"type"`
	Style      int         `json:"style,omitempty"`
	Label      string      `json:"label,omitempty"`
	CustomID   string      `json:"custom_id,omitempty"`
	Components []component `json:"components,omitempty"`
}

func button(style int, label, id string) component {
	return component{Type: 2, Style: style, Label: label, CustomID: id}
}

// rows puts buttons into action rows of five.
func rows(btns []component) []component {
	out := []component{}
	for len(btns) > 0 {
		n := min(5, len(btns))
		out = append(out, component{Type: 1, Components: btns[:n]})
		btns = btns[n:]
	}
	return out
}

// message is every message the bot sends or edits. It has no content, only embeds
// and buttons, and MarshalJSON adds the empty allowed_mentions that nothing can leave
// out. An edit without buttons takes the old ones away.
type message struct {
	Embeds  []embed
	Buttons []component
	Nonce   string // Discord takes a message with the same nonce only once in some minutes
	Key     string // of the buttons of Ask; never sent
	Ask     *ask   // the proposal this message shows; never sent
}

func (m message) MarshalJSON() ([]byte, error) {
	out := map[string]any{"embeds": m.Embeds, "components": rows(m.Buttons),
		"allowed_mentions": map[string]any{"parse": []string{}}}
	if m.Nonce != "" {
		out["nonce"], out["enforce_nonce"] = m.Nonce, true
	}
	return json.Marshal(out)
}

// send posts a message and returns its id.
func (r *rest) send(ctx context.Context, channel string, m message) (string, error) {
	p := "/channels/" + channel + "/messages"
	var got struct {
		ID string `json:"id"`
	}
	err := r.call(ctx, http.MethodPost, "POST "+p, p, m, &got)
	return got.ID, err
}
