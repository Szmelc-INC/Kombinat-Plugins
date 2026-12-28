package dc

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"
)

// The states of the bot in status.json.
const (
	stSetup      = "setup"      // something is missing; see the detail
	stConnecting = "connecting" // on the way, or trying again
	stOnline     = "online"
	stFailed     = "failed" // Discord refused for good
)

// status is what the running bot tells the cli through KOMBINAT_DATA.
type status struct {
	State     string    `json:"state"`
	Detail    string    `json:"detail"`
	Since     time.Time `json:"since"`
	Seen      time.Time `json:"seen"`
	Sent      int       `json:"messages_sent"`
	Commands  int       `json:"commands"`
	Ignored   int       `json:"ignored"`
	LastError string    `json:"last_error"`
}

type app struct {
	cfg   Config
	data  string
	bus   *bus
	rest  *rest
	x     texts
	logf  func(string, ...any)
	slots chan struct{} // owner actions at once

	mu      sync.Mutex
	st      status
	appID   string
	botID   string // the bot as a user
	listed  bool   // commands are registered
	told    map[string]time.Time
	reviews map[string]*review
	talk    chat                     // kept in chat.json
	wake    map[string]chan struct{} // channel → an answer may be ready
	now     report                   // what the log should say

	chats sync.WaitGroup // sentences and answers under way

	telling sync.Mutex // one teller at a time; guards what follows
	last    report     // the problem the log knows, kept in problem.json
	greeted bool       // discord.online was recorded in this start
	mute    string     // why the last event was not recorded
}

// report is what the event log says about the connection: a problem, or online.
type report struct {
	State   string `json:"state"`
	Problem string `json:"problem"`
	File    string `json:"file"` // the refused token's file: a new one refused again is news
}

// Daemon is the worker entrypoint. It never exits because of a problem of the
// setup or a refusal by Discord: the core would start it again for ever.
func Daemon(stderr io.Writer) int {
	logf := func(f string, a ...any) {
		fmt.Fprintf(stderr, "%s discord: %s\n", time.Now().UTC().Format(time.RFC3339), fmt.Sprintf(f, a...))
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()
	cfg, err := LoadConfig(os.Getenv("KOMBINAT_CONFIG"))
	a := &app{cfg: cfg, data: os.Getenv("KOMBINAT_DATA"), bus: newBus(), x: loadTexts(cfg.Output.Locale), logf: logf,
		slots: make(chan struct{}, 4), told: map[string]time.Time{}, reviews: map[string]*review{}, talk: loadChat(os.Getenv("KOMBINAT_DATA")), wake: map[string]chan struct{}{}}
	if a.data == "" {
		logf("KOMBINAT_DATA is not set: the bot runs under kombinat serve")
		return exitConfig
	}
	if raw, err := os.ReadFile(filepath.Join(a.data, "problem.json")); err == nil {
		_ = json.Unmarshal(raw, &a.last)
	}
	go a.heartbeat(ctx)
	problem, missing := "", refused{}
	if err != nil {
		problem = err.Error()
	} else if miss := cfg.Missing(); len(miss) > 0 {
		problem = strings.Join(miss, "; ")
	} else if a.bus == nil {
		problem = "the grants events.read and modules.call are missing"
	} else if _, err := a.bus.latest(ctx); errors.As(err, &missing) {
		problem = err.Error()
	} else if _, err := a.bus.modules(ctx); errors.As(err, &missing) {
		problem = err.Error()
	}
	if problem != "" {
		a.problem(ctx, stSetup, problem, "")
		<-ctx.Done()
		return exitOK
	}
	old := ""
	for {
		token, file := a.awaitToken(ctx, old)
		if token == "" {
			return exitOK
		}
		err := a.serve(ctx, token)
		if ctx.Err() != nil {
			return exitOK
		}
		var f fatal
		again := errors.As(err, &f) && f.token
		if !again {
			file = ""
		}
		a.problem(ctx, stFailed, err.Error(), file)
		if !again {
			<-ctx.Done()
			return exitOK
		}
		old = token // only a new token is worth a new try
	}
}

// awaitToken returns the token once the file is right and holds something else
// than old, and a mark of that file; "" when ctx ends.
func (a *app) awaitToken(ctx context.Context, old string) (token, file string) {
	last := ""
	for {
		file := tokenMark(a.data) // before reading: a later change is a new file
		tok, err := readToken(a.data)
		if err == nil && tok != old {
			return tok, file
		}
		if err != nil && err.Error() != last {
			last = err.Error()
			a.problem(ctx, stSetup, last, "")
		}
		if sleep(ctx, 5*time.Second) != nil {
			return "", ""
		}
	}
}

// serve runs the gateway and the notifier until one of them meets a fatal problem.
func (a *app) serve(ctx context.Context, token string) error {
	loopback, _ := apiBase(a.cfg.Discord.APIURL)
	a.rest = newREST(a.cfg.Discord.APIURL, token)
	state := func(s, why string) {
		a.set(func(st *status) { st.State, st.Detail, st.Since = s, why, time.Now().UTC() })
	}
	state(stConnecting, "")
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	g := &gateway{rest: a.rest, loopback: loopback,
		onReady: func(id, bot string) {
			a.mu.Lock()
			a.appID, a.botID = id, bot
			a.mu.Unlock()
			go a.register(ctx, id)
		},
		onEvent: func(name string, d json.RawMessage) {
			switch name {
			case "INTERACTION_CREATE":
				a.interaction(ctx, d)
			case "MESSAGE_CREATE":
				a.heard(ctx, d)
			}
		},
		onState: func(online bool, why string) {
			if !online {
				a.logf("%s", why)
				state(stConnecting, why)
				return
			}
			state(stOnline, "")
			a.mu.Lock()
			a.now = report{State: stOnline}
			a.mu.Unlock()
			a.tell(ctx)
		}}
	if a.cfg.Chat.Enabled {
		g.intents = intentsChat
	}
	a.resume(ctx)
	errs := make(chan error, 2)
	go func() { errs <- g.run(ctx) }()
	go func() { errs <- a.notify(ctx) }()
	err := <-errs
	cancel()
	<-errs
	a.chats.Wait()
	return err
}

// first reports whether key was not told yet, or longer than every ago (0 = never again).
func (a *app) first(key string, every time.Duration) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	at, done := a.told[key]
	if done && (every == 0 || time.Since(at) < every) || !done && len(a.told) >= 500 {
		return false
	}
	a.told[key] = time.Now()
	return true
}

func (a *app) emit(ctx context.Context, action, subject, summary string, payload map[string]any) {
	if a.bus == nil {
		return // no bus, no events: the status says why
	}
	if err := a.bus.emit(ctx, action, subject, summary, payload); err != nil && ctx.Err() == nil {
		a.logf("event discord.%s: %v", action, err)
	}
}

func (a *app) problem(ctx context.Context, state, msg, file string) {
	a.logf("%s", msg)
	a.mu.Lock()
	a.now = report{state, msg, file}
	a.mu.Unlock()
	a.set(func(s *status) { s.State, s.Detail, s.LastError, s.Since = state, msg, msg, time.Now().UTC() })
	a.tell(ctx)
}

// tell records what changed since the log last heard of the connection: a problem
// when it appears or changes, its end with discord.online, and discord.online once
// a start. The bot starts with every start of the core, so what the log knows is
// kept in problem.json. What could not be recorded is tried again by the heartbeat.
func (a *app) tell(ctx context.Context) {
	a.telling.Lock()
	defer a.telling.Unlock()
	a.mu.Lock()
	now := a.now
	a.mu.Unlock()
	online := now.State == stOnline
	if a.bus == nil || now.State == "" || !online && now == a.last || online && a.greeted && a.last == (report{}) {
		return // nothing new, or no bus: then the status alone says why
	}
	action, summary := "problem", clip("The bot is not connected: "+now.Problem, 900)
	payload := map[string]any{"state": now.State, "problem": now.Problem}
	if online {
		action, summary, payload = "online", "The bot is connected to Discord", nil
		if a.last.Problem != "" {
			payload = map[string]any{"solved": a.last.Problem}
		}
	}
	if err := a.bus.emit(ctx, action, "discord", summary, payload); err != nil {
		if err.Error() != a.mute && ctx.Err() == nil {
			a.mute = err.Error()
			a.logf("event discord.%s: %v", action, err)
		}
		return
	}
	a.mute, a.last, a.greeted = "", now, a.greeted || online
	if online {
		a.last = report{}
	}
	if err := writeJSON(filepath.Join(a.data, "problem.json"), a.last); err != nil {
		a.logf("problem.json: %v", err)
	}
}

// set changes the status and writes it down.
func (a *app) set(f func(*status)) {
	a.mu.Lock()
	defer a.mu.Unlock()
	f(&a.st)
	a.st.Seen = time.Now().UTC()
	if err := writeJSON(filepath.Join(a.data, "status.json"), a.st); err != nil {
		a.logf("status: %v", err)
	}
}

func (a *app) heartbeat(ctx context.Context) {
	for sleep(ctx, 20*time.Second) == nil {
		a.set(func(*status) {})
		a.tell(ctx)
	}
}

// writeJSON replaces a private file in one step.
func writeJSON(path string, v any) error {
	raw, err := json.Marshal(v)
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".tmp-*") // mode 0600
	if err != nil {
		return err
	}
	_, err = f.Write(raw)
	if e := f.Close(); err == nil {
		err = e
	}
	if err == nil {
		err = os.Rename(f.Name(), path)
	}
	if err != nil {
		os.Remove(f.Name())
	}
	return err
}

// register tells Discord the bot's commands, once per process.
func (a *app) register(ctx context.Context, id string) {
	a.mu.Lock()
	done := a.listed
	a.listed = true
	a.mu.Unlock()
	if done {
		return
	}
	path := "/applications/" + id + "/guilds/" + a.cfg.Discord.GuildID + "/commands"
	if err := a.rest.call(ctx, http.MethodPut, "PUT "+path, path, commandList(a.x), nil); err != nil && ctx.Err() == nil {
		a.logf("commands not registered: %v", err)
		a.mu.Lock()
		a.listed = false // the next connection tries again
		a.mu.Unlock()
		a.set(func(s *status) { s.LastError = "commands not registered: " + err.Error() })
	}
}
