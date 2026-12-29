package ak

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
// of the whole run.
type bus struct {
	client   *http.Client
	deadline time.Time
}

func newBus(deadline time.Time) (*bus, error) {
	sock := os.Getenv("KOMBINAT_BUS")
	if sock == "" {
		return nil, fail("config", "no module bus: run through kombinat with the modules.call grant (modules.grants = [\"ask:*\"])")
	}
	return &bus{deadline: deadline, client: &http.Client{Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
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

// run runs another module's cli and returns its stdout; cut says that the
// core's output limit shortened it.
func (b *bus) run(module, stdin string, args ...string) (out string, cut bool, err error) {
	raw, err := json.Marshal(map[string]any{"entrypoint": "cli", "args": args, "stdin": stdin})
	if err != nil {
		return "", false, err
	}
	ctx, cancel := context.WithDeadline(context.Background(), b.deadline)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://bus/modules/"+module+"/run", bytes.NewReader(raw))
	if err != nil {
		return "", false, err
	}
	res, err := b.client.Do(req)
	if err != nil {
		return "", false, fmt.Errorf("%s did not answer in time: %w", module, err)
	}
	defer res.Body.Close()
	var doc struct {
		OK   bool `json:"ok"`
		Data struct {
			ExitCode  int    `json:"exit_code"`
			Stdout    string `json:"stdout"`
			Stderr    string `json:"stderr"`
			Truncated bool   `json:"truncated"`
			Error     string `json:"error"`
		} `json:"data"`
		Error string `json:"error"`
	}
	if err := json.NewDecoder(io.LimitReader(res.Body, 16<<20)).Decode(&doc); err != nil {
		return "", false, fmt.Errorf("%s: bad answer from the module bus: %w", module, err)
	}
	switch {
	case !doc.OK:
		return "", false, fail("config", "%s cannot be reached: %s", module, line(doc.Error, 300))
	case doc.Data.Error != "":
		return "", false, fmt.Errorf("%s: %s", module, line(doc.Data.Error, 300))
	case doc.Data.ExitCode != 0:
		msg := strings.TrimSpace(doc.Data.Stderr)
		msg = strings.TrimPrefix(msg[strings.LastIndexByte(msg, '\n')+1:], module+": ")
		return "", false, &refusal{module, doc.Data.ExitCode, line(msg, 300)}
	}
	return doc.Data.Stdout, doc.Data.Truncated, nil
}

// decode runs a command with --json and reads its answer into v.
func (b *bus) decode(v any, module, stdin string, args ...string) error {
	out, _, err := b.run(module, stdin, append([]string{"--json"}, args...)...)
	if err != nil {
		return err
	}
	if err := json.Unmarshal([]byte(out), v); err != nil {
		return fmt.Errorf("%s: its answer is not the expected JSON", module)
	}
	return nil
}

// fleetAgent is what ask reads of one agent in the registry.
type fleetAgent struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	Kind        string `json:"kind"`
	Model       string `json:"model"`
	Access      string `json:"access"`
	Tier        string `json:"tier"`
	Source      string `json:"source"`
	Found       bool   `json:"found"`
	Missing     string `json:"missing"`
}

// job is what ask reads of one job of the worker.
type job struct {
	ID        int64  `json:"id"`
	Tier      string `json:"tier"`
	State     string `json:"state"`
	Approval  int64  `json:"approval"`
	Started   string `json:"started_at"`
	Finished  string `json:"finished_at"`
	WallMS    int64  `json:"wall_ms"`
	Truncated bool   `json:"output_truncated"`
	Error     string `json:"error"`
	// A usage limit of the agent's service stopped it, and when it resets.
	Limit      bool   `json:"limit"`
	LimitUntil string `json:"limit_until"`
}

// emit writes one event for the core to record. Events never hold a question
// or an answer.
func emit(action string, id int64, summary string, payload map[string]any) {
	name := os.Getenv("KOMBINAT_EVENTS")
	if name == "" {
		return
	}
	raw, err := json.Marshal(map[string]any{"action": "ask." + action, "subject": fmt.Sprintf("question/%d", id), "summary": summary, "payload": payload})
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
