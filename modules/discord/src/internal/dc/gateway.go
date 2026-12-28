package dc

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"net/http"
	"sync/atomic"
	"time"
)

// fatal is a problem that connecting again cannot solve. Token says whether a new token could.
type fatal struct {
	msg   string
	token bool
}

func (f fatal) Error() string { return f.msg }

// gateway keeps one session with Discord's gateway alive. Without the chat it asks
// for no intents: commands and buttons arrive without any, and no message does.
type gateway struct {
	rest     *rest
	loopback bool
	intents  int
	onReady  func(app, bot string)
	onEvent  func(name string, data json.RawMessage)
	onState  func(online bool, why string)

	session, resumeURL string
	seq                atomic.Int64 // 0 = none yet
	dialFails          int
}

type gwPayload struct {
	Op int             `json:"op"`
	D  json.RawMessage `json:"d"`
	S  *int64          `json:"s"`
	T  string          `json:"t"`
}

func (g *gateway) forget() { g.session, g.resumeURL = "", ""; g.seq.Store(0) }

// run connects again and again until ctx ends or a problem is fatal.
func (g *gateway) run(ctx context.Context) error {
	wait := time.Second
	for {
		start := time.Now()
		err := g.connect(ctx)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		var f fatal
		if errors.As(err, &f) {
			return err
		}
		if badToken(err) {
			return fatal{"Discord refused the bot token", true}
		}
		var ce closeError
		if errors.As(err, &ce) {
			switch ce.Code {
			case 4004:
				return fatal{"Discord refused the bot token (4004)", true}
			case 4010, 4011, 4012, 4013, 4014:
				return fatal{fmt.Sprintf("Discord refused the connection for good (%d)", ce.Code), false}
			case 4003, 4007, 4009:
				g.forget()
			}
		}
		g.onState(false, err.Error())
		// Each identify counts against a daily limit, so short sessions wait longer and longer.
		if time.Since(start) > time.Minute {
			wait = time.Second
		}
		if err := sleep(ctx, wait+rand.N(wait)); err != nil {
			return err
		}
		wait = min(wait*2, 5*time.Minute)
	}
}

// address is where to connect: the session's own address to resume, else the one Discord names now.
func (g *gateway) address(ctx context.Context) (string, error) {
	if g.session != "" {
		if g.dialFails < 3 {
			return g.resumeURL, nil
		}
		g.forget()
	}
	for {
		var got struct {
			URL   string `json:"url"`
			Limit struct {
				Total      int   `json:"total"`
				Remaining  int   `json:"remaining"`
				ResetAfter int64 `json:"reset_after"`
			} `json:"session_start_limit"`
		}
		if err := g.rest.call(ctx, http.MethodGet, "GET /gateway/bot", "/gateway/bot", nil, &got); err != nil {
			return "", err
		}
		// Past the limit Discord resets the token: stop well before it.
		if got.Limit.Total == 0 || got.Limit.Remaining > got.Limit.Total/20 {
			return got.URL, nil
		}
		g.onState(false, "too many connections today; waiting for Discord's limit to reset")
		if err := sleep(ctx, time.Duration(got.Limit.ResetAfter)*time.Millisecond+time.Minute); err != nil {
			return "", err
		}
	}
}

// connect runs one connection to its end.
func (g *gateway) connect(ctx context.Context) error {
	addr, err := g.address(ctx)
	if err != nil {
		return err
	}
	u, err := gatewayURL(addr, g.loopback)
	if err != nil {
		g.forget()
		return err
	}
	conn, err := dialWS(ctx, u)
	if err != nil {
		g.dialFails++
		return fmt.Errorf("the gateway cannot be reached: %w", err)
	}
	g.dialFails = 0
	// A shutdown ends the session (1000); every other way out keeps it for a resume (4000).
	stop := context.AfterFunc(ctx, func() { conn.close(1000) })
	defer func() {
		if stop() {
			conn.close(4000)
		}
	}()
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	send := func(op int, d any) error {
		raw, err := json.Marshal(map[string]any{"op": op, "d": d})
		if err != nil {
			return err
		}
		return conn.write(opText, raw)
	}
	acked := atomic.Bool{}
	acked.Store(true)
	beat := func() error {
		if s := g.seq.Load(); s > 0 {
			return send(1, s)
		}
		return send(1, nil)
	}
	_ = conn.c.SetReadDeadline(time.Now().Add(30 * time.Second)) // for Hello
	for hello := false; ; {
		raw, err := conn.read()
		if err != nil {
			return err
		}
		var p gwPayload
		if err := json.Unmarshal(raw, &p); err != nil {
			return errors.New("the gateway sent no JSON")
		}
		if p.S != nil {
			g.seq.Store(*p.S)
		}
		switch p.Op {
		case 10:
			var d struct {
				Interval int64 `json:"heartbeat_interval"`
			}
			if json.Unmarshal(p.D, &d) != nil || d.Interval < 10 || hello {
				return errors.New("the gateway sent no usable hello")
			}
			hello = true
			_ = conn.c.SetReadDeadline(time.Time{})
			every := time.Duration(d.Interval) * time.Millisecond
			go func() {
				if sleep(ctx, rand.N(every)) != nil {
					return
				}
				for {
					// No answer to the last beat: the connection is dead even if it looks open.
					if !acked.Swap(false) || beat() != nil {
						conn.close(4000)
						return
					}
					if sleep(ctx, every) != nil {
						return
					}
				}
			}()
			if g.session != "" {
				err = send(6, map[string]any{"token": g.rest.token, "session_id": g.session, "seq": g.seq.Load()})
			} else {
				err = send(2, map[string]any{"token": g.rest.token, "intents": g.intents,
					"properties": map[string]string{"os": "linux", "browser": "kombinat", "device": "kombinat"}})
			}
			if err != nil {
				return err
			}
		case 1:
			if err := beat(); err != nil {
				return err
			}
		case 11:
			acked.Store(true)
		case 7:
			return errors.New("the gateway asked to connect again")
		case 9:
			var again bool
			_ = json.Unmarshal(p.D, &again)
			if !again {
				g.forget()
			}
			return errors.New("the gateway ended the session")
		case 0:
			g.dispatch(p)
		}
	}
}

func (g *gateway) dispatch(p gwPayload) {
	switch p.T {
	case "READY":
		var d struct {
			Session string `json:"session_id"`
			Resume  string `json:"resume_gateway_url"`
			App     struct {
				ID string `json:"id"`
			} `json:"application"`
			User account `json:"user"`
		}
		if json.Unmarshal(p.D, &d) != nil || d.App.ID == "" {
			return
		}
		g.session, g.resumeURL = d.Session, d.Resume
		g.onState(true, "")
		g.onReady(d.App.ID, d.User.ID)
	case "RESUMED":
		g.onState(true, "")
	default:
		g.onEvent(p.T, p.D)
	}
}
