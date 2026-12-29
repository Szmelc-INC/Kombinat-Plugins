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
	"reflect"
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
	// What a conversation needs to be offered again when it is gone.
	Dir        string `json:"dir,omitempty"`
	Host       string `json:"host,omitempty"`
	PID        int    `json:"pid,omitempty"`
	StartedAt  string `json:"started_at,omitempty"`
	LastPrompt string `json:"last_prompt,omitempty"`
	Resume     string `json:"resume,omitempty"`
	Saved      bool   `json:"saved,omitempty"`
	Source     string `json:"source,omitempty"`
}

type memory struct {
	At       time.Time       `json:"at"`
	Sessions map[string]past `json:"sessions"`
	Lost     []gone          `json:"lost,omitempty"`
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

// After a longer pause old news is no news: the first look only remembers,
// and keeps what was open before the pause.
const newsAge = 5 * time.Minute

// An unchanged memory is written this often, so that the time of the last look
// stays close to the truth without a write at every look.
const saveEvery = time.Minute

// compare answers what changed since the last look and what to remember now.
// Sessions of a source that cannot be read right now (away says so) stay as
// they were: a drive that is away closed nothing.
func compare(old memory, now []Session, at time.Time, finishedAfter time.Duration, rules lostRules, away func(source string) bool) ([]change, memory) {
	next := memory{At: at, Sessions: map[string]past{}}
	kept := memory{At: old.At, Sessions: map[string]past{}, Lost: old.Lost}
	for id, was := range old.Sessions {
		if was.Source != "" && away(was.Source) {
			next.Sessions[id] = was
		} else {
			kept.Sessions[id] = was
		}
	}
	next.Lost = lose(kept, now, at, rules)
	fresh := old.Sessions != nil && at.Sub(old.At) < newsAge
	changes := []change{}
	for _, s := range now {
		was, known := old.Sessions[s.ID]
		p := past{Status: s.Status, Live: s.Live, Title: s.Title, Project: s.Project, Kind: s.Kind, Program: strings.HasPrefix(s.Entrypoint, "sdk"),
			Dir: s.Dir, Host: s.Host, PID: s.PID, StartedAt: s.StartedAt, LastPrompt: s.LastPrompt, Resume: s.Resume, Saved: s.saved, Source: s.source}
		if s.Kind == "background" {
			p.Resume = resume(s.Host, s.Dir, s.ID, "") // nothing is left to attach to
		}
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
	r := newReading(c)
	changes, _ := compare(loadMemory(), r.List(), time.Now(), time.Duration(c.Watch.FinishedAfterSeconds)*time.Second, c.lostRules(), r.away)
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
	if level == "" || ch.Program {
		return nil
	}
	body := ch.Project
	if ch.Reason != "" {
		body += ": " + ch.Reason
	}
	return b.notify(ctx, c, level, t("notify."+ch.What, "{title}", ch.Title), line(body, 300))
}

// reportLost says once that several open conversations went away together.
func (b *bus) reportLost(ctx context.Context, c Config, t func(string, ...string) string, n int) error {
	ev := map[string]any{"action": "sessions.lost", "subject": "sessions", "summary": fmt.Sprintf("%d conversations that were open are gone", n), "payload": map[string]any{"count": n}}
	if err := b.post(ctx, "/events", ev, nil); err != nil {
		return err
	}
	return b.notify(ctx, c, "attention", t("notify.lost", "{count}", fmt.Sprint(n)), t("notify.lost.how"))
}

func (b *bus) notify(ctx context.Context, c Config, level, title, body string) error {
	if !c.Watch.Notify || c.Watch.Module == "" {
		return nil
	}
	var res struct {
		ExitCode int    `json:"exit_code"`
		Status   string `json:"status"`
		Stderr   string `json:"stderr"`
	}
	args := []string{"send", level, title, body}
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
	mem := loadMemory()
	var saved memory
	tick := time.NewTicker(time.Duration(c.Watch.Seconds) * time.Second)
	defer tick.Stop()
	said := ""
	for {
		r := newReading(c)
		var changes []change
		changes, mem = compare(mem, r.List(), time.Now(), time.Duration(c.Watch.FinishedAfterSeconds)*time.Second, c.lostRules(), r.away)
		lost := tell(mem.Lost, mem.At)
		r.save()
		var problem error
		if mem.At.Sub(saved.At) >= saveEvery || !reflect.DeepEqual(mem.Sessions, saved.Sessions) || !slices.Equal(mem.Lost, saved.Lost) {
			if problem = saveMemory(mem); problem == nil {
				saved = mem
				saved.Lost = slices.Clone(mem.Lost)
			}
		}
		if lost > 0 {
			if err := b.reportLost(ctx, c, t, lost); err != nil && ctx.Err() == nil {
				problem = err
			}
		}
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
