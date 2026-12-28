package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"strings"
	"unicode"
)

// refusal is another module's run that ended with an exit code of its own.
type refusal struct {
	module string
	exit   int
	msg    string
}

func (r refusal) Error() string { return fmt.Sprintf("%s exited %d: %s", r.module, r.exit, r.msg) }

// call runs a module's cli with --json over the module bus and decodes its answer.
func call(ctx context.Context, module string, into any, args ...string) error {
	sock := os.Getenv("KOMBINAT_BUS")
	if sock == "" {
		return fail(exitConfig, "no module bus: grant capabilities:modules.call in config/core.local.toml")
	}
	body, err := json.Marshal(map[string]any{"entrypoint": "cli", "args": append([]string{"--json"}, args...)})
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://bus/modules/"+module+"/run", bytes.NewReader(body))
	if err != nil {
		return err
	}
	client := &http.Client{Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", sock)
	}}}
	res, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("module bus: %w", err)
	}
	defer res.Body.Close()
	var got struct {
		OK   bool `json:"ok"`
		Data struct {
			ExitCode int    `json:"exit_code"`
			Stdout   string `json:"stdout"`
			Stderr   string `json:"stderr"`
			Error    string `json:"error"`
		} `json:"data"`
		Error string `json:"error"`
	}
	if err := json.NewDecoder(io.LimitReader(res.Body, 16<<20)).Decode(&got); err != nil {
		return fmt.Errorf("module bus: bad answer: %w", err)
	}
	if !got.OK {
		if res.StatusCode == http.StatusForbidden {
			return fail(exitConfig, "module bus: %s", clean(got.Error))
		}
		return fmt.Errorf("%s: %s", module, clean(got.Error))
	}
	if d := got.Data; d.ExitCode != 0 || d.Error != "" {
		msg := strings.TrimSpace(d.Stderr)
		if msg == "" {
			msg = d.Error
		}
		return refusal{module, d.ExitCode, clean(msg[strings.LastIndexByte(msg, '\n')+1:])}
	}
	if err := json.Unmarshal([]byte(got.Data.Stdout), into); err != nil {
		return fmt.Errorf("%s: its answer cannot be read: %w", module, err)
	}
	return nil
}

// exitOf is the exit code another module answered with, -1 when it gave none.
func exitOf(err error) int {
	var r refusal
	if errors.As(err, &r) {
		return r.exit
	}
	return -1
}

// emit records one capabilities.* event of a one-shot run.
func emit(action, subject, summary string, payload map[string]any) error {
	path := os.Getenv("KOMBINAT_EVENTS")
	if path == "" {
		return nil
	}
	raw, err := json.Marshal(map[string]any{"action": "capabilities." + action, "subject": subject, "summary": summary, "payload": payload})
	if err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0)
	if err != nil {
		return err
	}
	defer f.Close()
	_, err = f.Write(append(raw, '\n'))
	return err
}

// clean makes another module's text safe for a terminal and short.
func clean(s string) string {
	s = strings.Map(func(r rune) rune {
		if !unicode.IsPrint(r) {
			return ' '
		}
		return r
	}, s)
	if r := []rune(s); len(r) > 300 {
		s = string(r[:300]) + "…"
	}
	return s
}
