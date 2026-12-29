package vo

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"time"
)

// busWait bounds one request on the module bus, clear of the core's 30 s.
const busWait = 20 * time.Second

// bus sends one request to the core's module bus and decodes its data.
func bus(method, path string, body, v any) error {
	sock := os.Getenv("KOMBINAT_BUS")
	if sock == "" {
		return fail("config", "no module bus: the human must grant modules.call (modules.grants = [\"voice:modules.call\"])")
	}
	raw, err := json.Marshal(body)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), busWait)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, method, "http://bus"+path, bytes.NewReader(raw))
	if err != nil {
		return err
	}
	client := &http.Client{Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", sock)
	}}}
	res, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("the module bus did not answer: %w", err)
	}
	defer res.Body.Close()
	var doc struct {
		OK    bool            `json:"ok"`
		Data  json.RawMessage `json:"data"`
		Error string          `json:"error"`
	}
	if err := json.NewDecoder(io.LimitReader(res.Body, 8<<20)).Decode(&doc); err != nil {
		return fmt.Errorf("bad answer from the module bus: %w", err)
	}
	if !doc.OK {
		return fail("config", "%s", clean(doc.Error, 300))
	}
	return json.Unmarshal(doc.Data, v)
}

// ask sends one request to another module's api entrypoint and decodes the
// data of its answer. The codes it passes on are the ones a caller can act on.
func ask(module string, request map[string]any, v any) error {
	stdin, err := json.Marshal(request)
	if err != nil {
		return err
	}
	var res struct {
		Stdout string `json:"stdout"`
		Error  string `json:"error"`
	}
	if err := bus(http.MethodPost, "/modules/"+module+"/run", map[string]any{"entrypoint": "api", "stdin": string(stdin)}, &res); err != nil {
		return fail(codeOf(err), "%s cannot be reached: %s", module, err.Error())
	}
	if res.Error != "" {
		return fail("internal", "%s: %s", module, clean(res.Error, 300))
	}
	var doc struct {
		OK    bool            `json:"ok"`
		Data  json.RawMessage `json:"data"`
		Error struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if json.Unmarshal([]byte(res.Stdout), &doc) != nil {
		return fail("internal", "%s: its answer is not the expected JSON", module)
	}
	if !doc.OK {
		code := doc.Error.Code
		if _, known := exitCodes[code]; !known {
			code = "internal"
		}
		return fail(code, "%s: %s", module, clean(doc.Error.Message, 300))
	}
	if json.Unmarshal(doc.Data, v) != nil {
		return fail("internal", "%s: its answer does not follow the contract", module)
	}
	return nil
}

// reach says whether other modules can be used now: "ok", "off" or "grant".
func reach(names ...string) map[string]string {
	out := map[string]string{}
	var all []struct {
		Name   string `json:"name"`
		Status string `json:"status"`
	}
	err := bus(http.MethodGet, "/modules", nil, &all)
	for _, name := range names {
		out[name] = "off"
		if err != nil {
			out[name] = "grant"
		}
		for _, m := range all {
			if m.Name == name && m.Status == "running" {
				out[name] = "ok"
			}
		}
	}
	return out
}

// news answers the id of the newest event of this module's conversation past the id after, or after itself when
// none came within wait. Reading the log writes nothing into it.
func news(after int64, wait time.Duration) (int64, error) {
	q := url.Values{"subject": {"conversation/" + conversation}, "after": {strconv.FormatInt(after, 10)}, "wait": {strconv.Itoa(int(wait / time.Second))}, "limit": {"50"}}
	var got []struct {
		ID int64 `json:"id"`
	}
	if err := bus(http.MethodGet, "/events?"+q.Encode(), nil, &got); err != nil {
		return after, err
	}
	for _, e := range got {
		after = max(after, e.ID)
	}
	return after, nil
}

// emit writes one event for the core to record. Events never hold sound or text.
func emit(action, subject, summary string, payload map[string]any) {
	name := os.Getenv("KOMBINAT_EVENTS")
	if name == "" {
		return
	}
	raw, err := json.Marshal(map[string]any{"action": "voice." + action, "subject": subject, "summary": summary, "payload": payload})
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
