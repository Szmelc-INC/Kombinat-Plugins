package po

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

// busCall sends one request to the module bus of the core and decodes its data.
func busCall(ctx context.Context, grant, method, path string, body, into any) error {
	sock := os.Getenv("KOMBINAT_BUS")
	if sock == "" {
		return fail("config", "no module bus: grant policies:%s in config/core.local.toml and restart the core", grant)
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
	client := &http.Client{Transport: &http.Transport{DisableKeepAlives: true, DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", sock)
	}}}
	res, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("module bus: %w", err)
	}
	defer res.Body.Close()
	var got struct {
		OK    bool            `json:"ok"`
		Data  json.RawMessage `json:"data"`
		Error string          `json:"error"`
	}
	if err := json.NewDecoder(io.LimitReader(res.Body, 32<<20)).Decode(&got); err != nil {
		return fmt.Errorf("module bus: bad answer: %w", err)
	}
	if !got.OK {
		if res.StatusCode == http.StatusForbidden || res.StatusCode == http.StatusNotFound {
			return fail("config", "module bus: %s", got.Error)
		}
		return fmt.Errorf("module bus: %s", got.Error)
	}
	return json.Unmarshal(got.Data, into)
}

type logEvent struct {
	ID      int64          `json:"id"`
	TS      time.Time      `json:"ts"`
	Actor   string         `json:"actor"`
	Action  string         `json:"action"`
	Payload map[string]any `json:"payload"`
}

// Approval is what this module reads of a request in the approvals module.
type Approval struct {
	ID         int64   `json:"id"`
	Tier       string  `json:"tier"`
	Title      string  `json:"title"`
	Detail     string  `json:"detail"`
	Digest     string  `json:"digest"`
	State      string  `json:"state"`
	ValidUntil *string `json:"valid_until"`
}

type approvalDoc struct {
	Request Approval `json:"request"`
	Stamps  []struct {
		Verdict string `json:"verdict"`
		By      string `json:"by"`
		Actor   string `json:"actor"`
	} `json:"stamps"`
}

// byRule reports whether the approvals module let the request pass by itself:
// it stamps such a request as "policy", a name nobody else may use.
func (d approvalDoc) byRule() bool {
	for _, s := range d.Stamps {
		if s.Verdict == "approve" && s.By == "policy" {
			return true
		}
	}
	return false
}

// unchecked reports whether the request was approved without a record of who
// did it: approvals before 0.2.0 let every caller stamp.
func (d approvalDoc) unchecked() bool {
	for _, s := range d.Stamps {
		if s.Verdict == "approve" && s.Actor == "" {
			return true
		}
	}
	return false
}

// approvals runs one operation of the approvals module.
func approvals(ctx context.Context, c Config, req map[string]any) (approvalDoc, error) {
	var doc approvalDoc
	in, err := json.Marshal(req)
	if err != nil {
		return doc, err
	}
	var run struct {
		ExitCode int    `json:"exit_code"`
		Stdout   string `json:"stdout"`
		Error    string `json:"error"`
	}
	body := map[string]any{"entrypoint": "api", "stdin": string(in)}
	if err := busCall(ctx, "modules.call", http.MethodPost, "/modules/"+c.Modules.Approvals+"/run", body, &run); err != nil {
		return doc, err
	}
	var got struct {
		OK    bool         `json:"ok"`
		Data  *approvalDoc `json:"data"`
		Error struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal([]byte(run.Stdout), &got); err != nil || run.Error != "" {
		return doc, fmt.Errorf("%s: exit %d, no readable answer: %s", c.Modules.Approvals, run.ExitCode, run.Error)
	}
	if !got.OK {
		code := got.Error.Code
		if exitCodes[code] == 0 || code == Never {
			code = "internal"
		}
		return doc, fail(code, "%s: %s", c.Modules.Approvals, got.Error.Message)
	}
	if run.ExitCode != 0 || got.Data == nil || got.Data.Request.ID < 1 {
		return doc, fmt.Errorf("%s: exit %d with an answer that names no request", c.Modules.Approvals, run.ExitCode)
	}
	return *got.Data, nil
}

// requester is a readable label for the approvals queue; the stamped text names the real actor.
func requester(actor string) string {
	s := strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '.' || r == '-' {
			return r
		}
		return '-'
	}, strings.ToLower(actor))
	return ("policies." + s)[:min(64, len("policies.")+len(s))]
}
