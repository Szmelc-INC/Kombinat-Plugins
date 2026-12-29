package sw

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"strings"
	"time"
)

// bus runs other modules over KOMBINAT_BUS; every call ends by the deadline
// of the whole run, which the core stops after 30 seconds.
type bus struct {
	client   *http.Client
	deadline time.Time
}

func newBus() (*bus, error) {
	sock := os.Getenv("KOMBINAT_BUS")
	if sock == "" {
		return nil, fail("config", "no module bus: run through kombinat with the modules.call grant (modules.grants = [\"skill-workshop:*\"])")
	}
	return &bus{deadline: time.Now().Add(26 * time.Second), client: &http.Client{Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", sock)
	}}}}, nil
}

// refusal is another module's run that ended with an exit code of its own.
type refusal struct {
	module string
	code   int
	msg    string
}

func (r *refusal) Error() string { return r.module + ": " + r.msg }

// run runs an entrypoint of another module and returns its stdout.
func (b *bus) run(module, entrypoint, stdin string, args ...string) (string, error) {
	raw, err := json.Marshal(map[string]any{"entrypoint": entrypoint, "args": args, "stdin": stdin})
	if err != nil {
		return "", err
	}
	ctx, cancel := context.WithDeadline(context.Background(), b.deadline)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://bus/modules/"+module+"/run", bytes.NewReader(raw))
	if err != nil {
		return "", err
	}
	res, err := b.client.Do(req)
	if err != nil {
		return "", fmt.Errorf("%s did not answer in time: %w", module, err)
	}
	defer res.Body.Close()
	var doc struct {
		OK   bool `json:"ok"`
		Data struct {
			ExitCode int    `json:"exit_code"`
			Stdout   string `json:"stdout"`
			Stderr   string `json:"stderr"`
			Error    string `json:"error"`
		} `json:"data"`
		Error string `json:"error"`
	}
	if err := json.NewDecoder(io.LimitReader(res.Body, 16<<20)).Decode(&doc); err != nil {
		return "", fmt.Errorf("%s: bad answer from the module bus: %w", module, err)
	}
	switch {
	case !doc.OK:
		return "", fail("config", "%s cannot be reached: %s", module, line(doc.Error, 300))
	case doc.Data.Error != "":
		return "", fmt.Errorf("%s: %s", module, line(doc.Data.Error, 300))
	case doc.Data.ExitCode != 0:
		msg := strings.TrimSpace(doc.Data.Stderr)
		msg = strings.TrimPrefix(msg[strings.LastIndexByte(msg, '\n')+1:], module+": ")
		return doc.Data.Stdout, &refusal{module, doc.Data.ExitCode, line(msg, 300)}
	}
	return doc.Data.Stdout, nil
}

// cli runs a command with --json and reads its answer into v.
func (b *bus) cli(v any, module, stdin string, args ...string) error {
	out, err := b.run(module, "cli", stdin, append([]string{"--json"}, args...)...)
	if err != nil {
		return err
	}
	if err := json.Unmarshal([]byte(out), v); err != nil {
		return fmt.Errorf("%s: its answer is not the expected JSON", module)
	}
	return nil
}

// api sends one request to a module's api entrypoint and reads its data into v.
func (b *bus) api(v any, module string, request map[string]any) error {
	raw, err := json.Marshal(request)
	if err != nil {
		return err
	}
	out, err := b.run(module, "api", string(raw))
	refused, _ := err.(*refusal)
	if err != nil && refused == nil {
		return err
	}
	var doc struct {
		OK    bool            `json:"ok"`
		Data  json.RawMessage `json:"data"`
		Error struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	bad := json.Unmarshal([]byte(out), &doc)
	if refused != nil {
		if bad == nil && doc.Error.Message != "" {
			refused.msg = line(doc.Error.Message, 300)
		}
		return refused
	}
	if bad != nil || !doc.OK || json.Unmarshal(doc.Data, v) != nil {
		return fmt.Errorf("%s: its answer is not the expected JSON", module)
	}
	return nil
}

// session is what this module reads of one past session.
type session struct {
	ID      string `json:"id"`
	Title   string `json:"title"`
	Project string `json:"project"`
	Dir     string `json:"dir"`
	Host    string `json:"host"`
	Since   string `json:"since"`
}

// history asks the sessions module for past conversations, newest first.
func (b *bus) history(c Config) ([]session, error) {
	var doc struct {
		Sessions []session `json:"sessions"`
	}
	err := b.api(&doc, c.Modules.Sessions, map[string]any{"op": "history"})
	return doc.Sessions, err
}

// fleetAgent is what this module reads of one agent in the registry.
type fleetAgent struct {
	Name    string `json:"name"`
	Kind    string `json:"kind"`
	Model   string `json:"model"`
	Access  string `json:"access"`
	Tier    string `json:"tier"`
	Source  string `json:"source"`
	Found   bool   `json:"found"`
	Missing string `json:"missing"`
	// Shares is nil when the fleet does not say.
	Shares *bool `json:"shares_prompts"`
}

// job is what this module reads of one job of the worker.
type job struct {
	ID    int64  `json:"id"`
	Tier  string `json:"tier"`
	State string `json:"state"`
	Error string `json:"error"`
	// A usage limit of the agent's service stopped it, and when it resets.
	Limit      bool   `json:"limit"`
	LimitUntil string `json:"limit_until"`
}

// emit writes one event for the core to record. Events never hold the text of
// a skill, a draft or a session.
func emit(action, subject, summary string, payload map[string]any) {
	name := os.Getenv("KOMBINAT_EVENTS")
	if name == "" {
		return
	}
	raw, err := json.Marshal(map[string]any{"action": "skill-workshop." + action, "subject": subject, "summary": summary, "payload": payload})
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
