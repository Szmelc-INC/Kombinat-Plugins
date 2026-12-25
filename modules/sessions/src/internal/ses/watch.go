package ses

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/signal"
	"slices"
	"strings"
	"syscall"
	"time"
)

// past is what the watcher remembers of a session between two looks.
type past struct {
	Status  string    `json:"status"`
	Working time.Time `json:"working"`
	Live    bool      `json:"live"`
	Title   string    `json:"title"`
	Project string    `json:"project"`
	Kind    string    `json:"kind"`
	Program bool      `json:"program"`
}

type memory struct {
	At       time.Time       `json:"at"`
	Sessions map[string]past `json:"sessions"`
}

type change struct {
	What    string `json:"what"` // started, waiting, failed, finished or ended
	ID      string `json:"id"`
	Title   string `json:"title"`
	Project string `json:"project"`
	Kind    string `json:"kind"`
	Reason  string `json:"reason,omitempty"`
	Program bool   `json:"program"` // started by a program, not by a person
}

// After a longer pause old news is no news: the first look only remembers.
const newsAge = 5 * time.Minute

// compare answers what changed since the last look and what to remember now.
func compare(old memory, now []Session, at time.Time, finishedAfter time.Duration) ([]change, memory) {
	next := memory{at, map[string]past{}}
	fresh := old.Sessions != nil && at.Sub(old.At) < newsAge
	changes := []change{}
	for _, s := range now {
		was, known := old.Sessions[s.ID]
		p := past{Status: s.Status, Live: s.Live, Title: s.Title, Project: s.Project, Kind: s.Kind, Program: strings.HasPrefix(s.Entrypoint, "sdk")}
		if s.Status == "working" {
			p.Working = at
			if known && was.Status == "working" {
				p.Working = was.Working
			}
		}
		next.Sessions[s.ID] = p
		if !fresh {
			continue
		}
		add := func(what string) {
			changes = append(changes, change{what, s.ID, s.Title, s.Project, s.Kind, s.Reason, p.Program})
		}
		if !known && s.Live {
			add("started")
		}
		if known && was.Status == s.Status {
			continue
		}
		switch {
		case s.Status == "waiting" || s.Status == "failed":
			add(s.Status)
		case s.Status == "done" && known:
			add("finished")
		case s.Status == "ready" && was.Status == "working" && at.Sub(was.Working) >= finishedAfter:
			// A quick answer in a window the human is looking at is no news.
			add("finished")
		}
	}
	if fresh {
		for id, was := range old.Sessions {
			if _, still := next.Sessions[id]; !still && was.Live {
				changes = append(changes, change{What: "ended", ID: id, Title: was.Title, Project: was.Project, Kind: was.Kind, Program: was.Program})
			}
		}
	}
	return changes, next
}

// lookOnce compares with the watcher's memory and changes nothing.
func lookOnce() ([]change, error) {
	c, err := loadConfig()
	if err == nil {
		err = hasData()
	}
	if err != nil {
		return nil, err
	}
	var old memory
	readJSON(dataFile("watch.json"), &old)
	changes, _ := compare(old, newReading(c).List(), time.Now(), time.Duration(c.Watch.FinishedAfterSeconds)*time.Second)
	return changes, nil
}

type bus struct{ client *http.Client }

func newBus() *bus {
	sock := os.Getenv("KOMBINAT_BUS")
	if sock == "" {
		return nil
	}
	return &bus{&http.Client{Timeout: 40 * time.Second, Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", sock)
	}}}}
}

func (b *bus) post(ctx context.Context, path string, body, into any) error {
	raw, err := json.Marshal(body)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://bus"+path, bytes.NewReader(raw))
	if err != nil {
		return err
	}
	res, err := b.client.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	var doc struct {
		OK    bool            `json:"ok"`
		Error string          `json:"error"`
		Data  json.RawMessage `json:"data"`
	}
	if err := json.NewDecoder(io.LimitReader(res.Body, 4<<20)).Decode(&doc); err != nil {
		return err
	}
	if !doc.OK {
		return fmt.Errorf("%s", doc.Error)
	}
	if into != nil {
		return json.Unmarshal(doc.Data, into)
	}
	return nil
}

var summaries = map[string]string{
	"started": "Session started", "waiting": "Session waits for the human", "failed": "Session failed",
	"finished": "Session finished its work", "ended": "Session ended",
}

var levels = map[string]string{"waiting": "attention", "failed": "error", "finished": "done"}

func (b *bus) report(ctx context.Context, c Config, t func(string, ...string) string, ch change) error {
	ev := map[string]any{"action": "sessions." + ch.What, "subject": ch.ID, "summary": summaries[ch.What] + ": " + ch.Title,
		"payload": map[string]any{"project": ch.Project, "kind": ch.Kind, "reason": ch.Reason, "program": ch.Program}}
	if err := b.post(ctx, "/events", ev, nil); err != nil {
		return err
	}
	level := levels[ch.What]
	if level == "" || !c.Watch.Notify || c.Watch.Module == "" || ch.Program {
		return nil
	}
	body := ch.Project
	if ch.Reason != "" {
		body += ": " + ch.Reason
	}
	var res struct {
		ExitCode int    `json:"exit_code"`
		Status   string `json:"status"`
		Stderr   string `json:"stderr"`
	}
	args := []string{"send", level, t("notify."+ch.What, "{title}", ch.Title), line(body, 300)}
	if err := b.post(ctx, "/modules/"+c.Watch.Module+"/run", map[string]any{"entrypoint": "cli", "args": args}, &res); err != nil {
		return err
	}
	if res.ExitCode != 0 || res.Status != "ok" {
		return fmt.Errorf("%s: %s (exit %d) %s", c.Watch.Module, res.Status, res.ExitCode, line(res.Stderr, 200))
	}
	return nil
}

// Watch looks every watch.seconds, records changes as events and tells the
// human through the notifications module.
func Watch(out, errOut io.Writer) int {
	c, err := loadConfig()
	if err == nil {
		err = hasData()
	}
	b := newBus()
	if err == nil && b == nil {
		err = fail("config", "no module bus: grant sessions:worker and sessions:modules.call in config/core.local.toml")
	}
	if err != nil {
		fmt.Fprintln(errOut, "sessions:", err)
		return exitCodes[codeOf(err)]
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()
	t := texts(c.Output.Locale)
	var mem memory
	readJSON(dataFile("watch.json"), &mem)
	tick := time.NewTicker(time.Duration(c.Watch.Seconds) * time.Second)
	defer tick.Stop()
	said := ""
	for {
		r := newReading(c)
		var changes []change
		changes, mem = compare(mem, r.List(), time.Now(), time.Duration(c.Watch.FinishedAfterSeconds)*time.Second)
		r.save()
		problem := writeJSON(dataFile("watch.json"), mem)
		slices.SortStableFunc(changes, func(a, b change) int { return cmp.Compare(a.ID, b.ID) })
		for _, ch := range changes {
			if err := b.report(ctx, c, t, ch); err != nil && ctx.Err() == nil {
				problem = err
			}
		}
		// The same problem is written once, not every few seconds.
		if now := fmt.Sprint(problem); problem != nil && now != said {
			logf(out, "%s", now)
			said = now
		} else if problem == nil {
			said = ""
		}
		select {
		case <-ctx.Done():
			return 0
		case <-tick.C:
		}
	}
}
