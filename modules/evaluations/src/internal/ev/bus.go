package ev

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
)

// bus is the module bus of the core. Without one, events go to
// KOMBINAT_EVENTS (a one-shot run) or nowhere (standalone).
type bus struct {
	sock, events string
	client       *http.Client
}

func newBus() *bus {
	b := &bus{sock: os.Getenv("KOMBINAT_BUS"), events: os.Getenv("KOMBINAT_EVENTS")}
	b.client = &http.Client{Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", b.sock)
	}}}
	return b
}

func (b *bus) do(ctx context.Context, method, path string, body, into any) error {
	if b.sock == "" {
		return fail("config", "no module bus: grant evaluations:modules.call and evaluations:events.read in config/core.local.toml")
	}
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
	var got struct {
		OK    bool            `json:"ok"`
		Data  json.RawMessage `json:"data"`
		Error string          `json:"error"`
	}
	if err := json.NewDecoder(io.LimitReader(res.Body, 16<<20)).Decode(&got); err != nil {
		return fmt.Errorf("module bus: bad answer: %w", err)
	}
	if !got.OK {
		if res.StatusCode == http.StatusForbidden {
			return fail("config", "module bus: %s", got.Error)
		}
		return fmt.Errorf("module bus: %s", got.Error)
	}
	if into != nil {
		return json.Unmarshal(got.Data, into)
	}
	return nil
}

type logEvent struct {
	ID      int64          `json:"id"`
	Action  string         `json:"action"`
	Payload map[string]any `json:"payload"`
}

func (b *bus) workerEvents(ctx context.Context, module string, after int64, limit int) ([]logEvent, error) {
	var got []logEvent
	q := url.Values{"action": {module}, "limit": {strconv.Itoa(limit)}}
	if after > 0 {
		q.Set("after", strconv.FormatInt(after, 10))
	}
	err := b.do(ctx, http.MethodGet, "/events?"+q.Encode(), nil, &got)
	return got, err
}

// emit records one evaluations.* event.
func (b *bus) emit(action, subject, summary string, payload map[string]any) error {
	if b.events == "" {
		return nil
	}
	raw, err := json.Marshal(map[string]any{"action": "evaluations." + action, "subject": subject, "summary": summary, "payload": payload})
	if err != nil {
		return err
	}
	f, err := os.OpenFile(b.events, os.O_WRONLY|os.O_APPEND, 0)
	if err != nil {
		return err
	}
	defer f.Close()
	_, err = f.Write(append(raw, '\n'))
	return err
}

// refusal is another module's run that ended with an exit code of its own.
type refusal struct {
	module string
	exit   int
	msg    string
}

func (r refusal) Error() string { return fmt.Sprintf("%s exited %d: %s", r.module, r.exit, r.msg) }

var errUnreadable = errors.New("the answer cannot be read")

// call runs a module's cli with --json and decodes what it prints.
func (b *bus) call(ctx context.Context, module, stdin string, into any, args ...string) error {
	var res struct {
		Status   string `json:"status"`
		ExitCode int    `json:"exit_code"`
		Stdout   string `json:"stdout"`
		Stderr   string `json:"stderr"`
		Error    string `json:"error"`
	}
	req := map[string]any{"entrypoint": "cli", "args": append([]string{"--json"}, args...)}
	if stdin != "" {
		req["stdin"] = stdin
	}
	if err := b.do(ctx, http.MethodPost, "/modules/"+module+"/run", req, &res); err != nil {
		return err
	}
	if res.ExitCode != 0 || res.Error != "" {
		msg := strings.TrimSpace(res.Stderr)
		if msg == "" {
			msg = res.Error
		}
		msg = msg[strings.LastIndexByte(msg, '\n')+1:]
		return refusal{module, res.ExitCode, head(printable(msg), 300)}
	}
	if err := json.Unmarshal([]byte(res.Stdout), into); err != nil {
		return fmt.Errorf("%s: %w: %v", module, errUnreadable, err)
	}
	return nil
}

func exitOf(err error) int {
	var r refusal
	if errors.As(err, &r) {
		return r.exit
	}
	return -1
}
