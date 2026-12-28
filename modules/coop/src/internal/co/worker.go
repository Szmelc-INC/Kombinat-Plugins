package co

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"sync"
	"syscall"
	"time"
)

// Strangers at the port would fill the log; stranger() says it once in a while.
var quiet = log.New(io.Discard, "", 0)

// event is one line of the log. It names peers and counts, never a text.
type event struct {
	Action  string         `json:"action"`
	Subject string         `json:"subject"`
	Summary string         `json:"summary"`
	Payload map[string]any `json:"payload"`
}

// emit writes an event of a run; the core reads the file when the run ends.
func emit(what, subject, summary string, payload map[string]any) {
	file := os.Getenv("KOMBINAT_EVENTS")
	if file == "" {
		return
	}
	raw, err := json.Marshal(event{"coop." + what, subject, summary, payload})
	if err != nil {
		return
	}
	f, err := os.OpenFile(file, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		return
	}
	defer f.Close()
	_, _ = f.Write(append(raw, '\n'))
}

// tell gives the events of one contact to put.
func tell(p *Peer, n news, put func(what, subject, summary string, payload map[string]any)) {
	subject := "peer/" + p.Name
	if n.messages+n.goals > 0 {
		put("received", subject, fmt.Sprintf("%s sent %d messages and %d goal changes", p.Name, n.messages, n.goals), map[string]any{"peer": p.Name, "messages": n.messages, "goals": n.goals})
	}
	if n.sent > 0 {
		put("delivered", subject, fmt.Sprintf("%d items reached %s", n.sent, p.Name), map[string]any{"peer": p.Name, "items": n.sent})
	}
	if n.turnedDown > 0 {
		put("refused", subject, fmt.Sprintf("%s does not take %d items", p.Name, n.turnedDown), map[string]any{"peer": p.Name, "items": n.turnedDown})
	}
	if n.back {
		put("connected", subject, p.Name+" answers again", map[string]any{"peer": p.Name})
	}
}

// bus talks to the core over KOMBINAT_BUS; nil without one.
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
		return errors.New(doc.Error)
	}
	if into != nil {
		return json.Unmarshal(doc.Data, into)
	}
	return nil
}

func (b *bus) notify(ctx context.Context, module, title, body string) error {
	var res struct {
		ExitCode int    `json:"exit_code"`
		Status   string `json:"status"`
	}
	err := b.post(ctx, "/modules/"+module+"/run", map[string]any{"entrypoint": "cli", "args": []string{"send", "attention", title, body}}, &res)
	if err == nil && (res.ExitCode != 0 || res.Status != "ok") {
		err = fmt.Errorf("%s (exit %d)", res.Status, res.ExitCode)
	}
	if err != nil {
		return fmt.Errorf("%s: %w", module, err)
	}
	return nil
}

// service is the running connection service.
type service struct {
	c    Config
	s    Store
	id   *Identity
	b    *bus
	t    func(string, ...string) string
	out  io.Writer
	news chan func() // events and notifications, in order and out of the way

	mu       sync.Mutex
	state    Service
	said     map[string]bool
	stranger time.Time
}

func (v *service) logf(format string, a ...any) {
	fmt.Fprintf(v.out, "%s "+format+"\n", append([]any{time.Now().Format(time.RFC3339)}, a...)...)
}

// once logs a problem when it is new, not every few seconds.
func (v *service) once(key string, err error) {
	v.mu.Lock()
	had := v.said[key]
	v.said[key] = err != nil
	v.mu.Unlock()
	if err != nil && !had {
		v.logf("%s: %v", key, err)
	}
}

func (v *service) later(fn func()) {
	select {
	case v.news <- fn:
	default: // an event is worth less than the connection
	}
}

func (v *service) event(ctx context.Context) func(what, subject, summary string, payload map[string]any) {
	return func(what, subject, summary string, payload map[string]any) {
		if v.b == nil {
			return
		}
		v.later(func() {
			v.once("events", v.b.post(ctx, "/events", event{"coop." + what, subject, summary, payload}, nil))
		})
	}
}

func (v *service) told(ctx context.Context, p *Peer, n news) {
	if !n.any() {
		return
	}
	tell(p, n, v.event(ctx))
	// One notification until the human looks, however many messages come.
	if n.first && v.b != nil && v.c.Notify.Module != "" {
		v.later(func() {
			v.once("notification", v.b.notify(ctx, v.c.Notify.Module, v.t("notify.title", "{name}", p.Name), v.t("notify.body")))
		})
	}
}

func (v *service) report() {
	v.mu.Lock()
	v.state.Running, v.state.At = true, time.Now().UTC()
	state := v.state
	v.mu.Unlock()
	v.once("service.json", writeFile(v.s.path("service.json"), state))
}

// open listens until ctx ends; a port that cannot be opened is tried again.
func (v *service) open(ctx context.Context) {
	h := &host{c: v.c, s: v.s, id: v.id, told: func(p *Peer, n news) { v.told(ctx, p, n) }, stranger: func() {
		v.mu.Lock()
		quietly := time.Since(v.stranger) < 10*time.Minute
		if !quietly {
			v.stranger = time.Now()
		}
		v.mu.Unlock()
		if !quietly {
			v.event(ctx)("stranger", "coop", "a key that is not paired tried to connect and was turned away", map[string]any{})
		}
	}}
	for ctx.Err() == nil {
		ln, err := net.Listen("tcp", v.c.listenOn())
		v.once("listen", err)
		v.mu.Lock()
		v.state.Listen, v.state.Problem = "", ""
		if err != nil {
			v.state.Problem = err.Error()
		} else {
			v.state.Listen = ln.Addr().String()
		}
		v.mu.Unlock()
		v.report()
		if err == nil {
			srv := h.server()
			stop := context.AfterFunc(ctx, func() { srv.Close() })
			err = srv.Serve(h.listener(ln))
			stop()
			srv.Close()
			if ctx.Err() == nil {
				v.once("listen", err)
			}
		}
		select {
		case <-ctx.Done():
		case <-time.After(15 * time.Second):
		}
	}
}

// Serve is the worker entrypoint: it answers peers when listening is on, and
// connects to every peer that has an address.
func Serve(out, errOut io.Writer) int {
	c, err := loadConfig()
	var s Store
	if err == nil {
		s, err = openStore()
	}
	var id *Identity
	if err == nil {
		id, err = s.identity()
	}
	if err != nil {
		fmt.Fprintln(errOut, "coop:", err)
		return exitCodes[codeOf(err)]
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()
	v := &service{c: c, s: s, id: id, b: newBus(), t: texts(c.Output.Locale), out: out, news: make(chan func(), 200), said: map[string]bool{}}
	go func() {
		for {
			select {
			case <-ctx.Done():
				return
			case fn := <-v.news:
				fn()
			}
		}
	}()
	var wg sync.WaitGroup
	if c.Listen.Enabled {
		wg.Go(func() { v.open(ctx) })
	}
	v.connect(ctx, &wg)
	wg.Wait()
	_ = os.Remove(s.path("service.json"))
	return 0
}

// line is the state of the connection to one peer.
type line struct {
	running bool
	again   bool // something was written while it ran
	next    time.Time
	fails   int
}

func (v *service) connect(ctx context.Context, wg *sync.WaitGroup) {
	var mu sync.Mutex
	lines := map[string]*line{}
	woken := ""
	var beat time.Time
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	for {
		if time.Since(beat) >= 10*time.Second {
			v.report()
			beat = time.Now()
		}
		now := v.s.woken()
		peers, err := v.due(lines, &mu, now != woken)
		v.once("peers", err)
		woken = now
		for _, p := range peers {
			mu.Lock()
			l := lines[p.ID]
			l.running = true
			mu.Unlock()
			wg.Go(func() {
				before := p.Problem
				got, n, err := talk(ctx, v.c, v.s, v.id, p.ID)
				mu.Lock()
				defer mu.Unlock()
				l.running = false
				if ctx.Err() != nil {
					return
				}
				wait := time.Duration(v.c.Sync.Seconds) * time.Second
				if err != nil {
					wait = max(wait, min(5*time.Minute, wait<<min(l.fails, 6)))
					l.fails++
				} else {
					l.fails = 0
				}
				l.next = time.Now().Add(wait)
				if l.again {
					l.again, l.next = false, time.Time{}
				}
				var t trouble
				if !errors.As(err, &t) && codeOf(err) != "not_found" {
					v.once("peer "+p.Name, err)
				}
				if got == nil {
					return
				}
				v.told(ctx, got, n)
				if t.code != "" && t.code != busy && before == "" {
					v.event(ctx)("unreachable", "peer/"+got.Name, got.Name+": "+t.Error(), map[string]any{"peer": got.Name, "problem": t.code})
				}
			})
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

// due names the peers to connect to now. The files are read only when one of
// them can be due.
func (v *service) due(lines map[string]*line, mu *sync.Mutex, woken bool) ([]*Peer, error) {
	mu.Lock()
	look := woken || len(lines) == 0
	for _, l := range lines {
		look = look || (!l.running && time.Now().After(l.next))
	}
	mu.Unlock()
	if !look {
		return nil, nil
	}
	all, err := v.s.peers()
	if err != nil {
		return nil, err
	}
	mu.Lock()
	defer mu.Unlock()
	due, here := []*Peer{}, map[string]bool{}
	for _, p := range all {
		here[p.ID] = true
		l := lines[p.ID]
		if l == nil {
			l = &line{}
			lines[p.ID] = l
		}
		switch {
		case p.Address == "":
			l.next = time.Now().Add(time.Hour) // they connect here; a new address wakes the service
		case l.running && woken:
			l.again = true // what was just written may have missed this contact
		case !l.running && (woken || time.Now().After(l.next)):
			due = append(due, p)
		}
	}
	for id := range lines {
		if !here[id] {
			delete(lines, id)
		}
	}
	return due, nil
}
