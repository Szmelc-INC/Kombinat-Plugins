// A stand-in for Discord on 127.0.0.1, for tests/discord.sh only: the REST calls and
// the gateway the module uses, strict where Discord is, plus /ctl to steer it.
package main

import (
	"bufio"
	"crypto/sha1"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"strings"
	"sync"
	"unicode/utf16"
)

const (
	appID = "900000000000000001"
	botID = "900000000000000002" // old applications have a bot with another id
)

type call struct {
	Method string          `json:"method"`
	Path   string          `json:"path"`
	Auth   bool            `json:"auth"`
	Body   json.RawMessage `json:"body,omitempty"`
}

type sent struct {
	seq int64
	raw []byte
}

type fake struct {
	mu     sync.Mutex
	token  string
	base   string
	calls  []call
	acked  map[string]bool // interactions answered already
	seq    int64
	events []sent
	conn   *peer
	modes  map[string]int // one-time faults: name → how often
	nextID int
	nonces map[string]string // nonce → the message that has it
	beats  int
	hello  int
}

func main() {
	f := &fake{token: os.Args[1], acked: map[string]bool{}, modes: map[string]int{}, nonces: map[string]string{}, hello: 300}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		panic(err)
	}
	f.base = ln.Addr().String()
	if err := os.WriteFile(os.Args[2], []byte(f.base), 0o600); err != nil {
		panic(err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /gw", f.gateway)
	mux.HandleFunc("GET /ctl/calls", func(w http.ResponseWriter, _ *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		_ = json.NewEncoder(w).Encode(f.calls)
	})
	mux.HandleFunc("GET /ctl/beats", func(w http.ResponseWriter, _ *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		fmt.Fprintln(w, f.beats)
	})
	mux.HandleFunc("POST /ctl/token", func(_ http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		f.mu.Lock()
		defer f.mu.Unlock()
		f.token = string(b)
	})
	mux.HandleFunc("POST /ctl/mode/{name}", func(_ http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.modes[r.PathValue("name")]++
	})
	mux.HandleFunc("POST /ctl/interaction", func(_ http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		f.dispatch("INTERACTION_CREATE", b)
	})
	mux.HandleFunc("POST /ctl/message", func(_ http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		f.dispatch("MESSAGE_CREATE", b)
	})
	mux.HandleFunc("POST /ctl/gateway/{what}", f.steer)
	mux.HandleFunc("/api/", f.rest)
	_ = http.Serve(ln, mux)
}

func (f *fake) once(mode string) bool {
	if f.modes[mode] > 0 {
		f.modes[mode]--
		return true
	}
	return false
}

func (f *fake) rest(w http.ResponseWriter, r *http.Request) {
	b, _ := io.ReadAll(r.Body)
	path := strings.TrimPrefix(r.URL.Path, "/api")
	f.mu.Lock()
	defer f.mu.Unlock()
	auth := r.Header.Get("Authorization")
	f.calls = append(f.calls, call{r.Method, path, auth != "", b})
	fail := func(status, code int) {
		w.WriteHeader(status)
		fmt.Fprintf(w, `{"message":"no","code":%d}`, code)
	}
	if !strings.HasPrefix(r.Header.Get("User-Agent"), "DiscordBot (") {
		fail(403, 0)
		return
	}
	parts := strings.Split(strings.Trim(path, "/"), "/")
	open := parts[0] == "interactions" || parts[0] == "webhooks"
	if !open && auth != "Bot "+f.token {
		fail(401, 0)
		return
	}
	if open && auth != "" {
		fail(400, 1) // the bot token has no business here
		return
	}
	// Every message must switch mentions off.
	strict := func() bool {
		var m struct {
			Mentions *struct {
				Parse []string `json:"parse"`
			} `json:"allowed_mentions"`
			Content string            `json:"content"`
			Nonce   string            `json:"nonce"`
			Once    bool              `json:"enforce_nonce"`
			Embeds  []json.RawMessage `json:"embeds"`
		}
		return json.Unmarshal(b, &m) == nil && m.Mentions != nil && m.Mentions.Parse != nil && len(m.Mentions.Parse) == 0 &&
			m.Content == "" && len(m.Embeds) > 0 && len(m.Embeds) <= 10 && len(m.Nonce) <= 25 && m.Once == (m.Nonce != "") && fits(m.Embeds)
	}
	switch {
	case path == "/gateway/bot":
		fmt.Fprintf(w, `{"url":"ws://%s/gw","shards":1,"session_start_limit":{"total":1000,"remaining":999,"reset_after":1000,"max_concurrency":1}}`, f.base)
	case r.Method == "PUT" && parts[0] == "applications" && parts[len(parts)-1] == "commands":
		_, _ = w.Write([]byte("[]"))
	case r.Method == "POST" && parts[0] == "channels" && parts[2] == "typing":
		w.WriteHeader(204)
	case r.Method == "POST" && parts[0] == "channels":
		switch {
		case f.once("limit"):
			w.Header().Set("Retry-After", "1")
			w.WriteHeader(429)
			_, _ = w.Write([]byte(`{"message":"slow","retry_after":0.6,"global":false}`))
		case f.once("broken"):
			fail(502, 0)
		case f.once("forbidden"):
			fail(403, 50001)
		case !strict():
			fail(400, 50035)
		default:
			var m struct {
				Nonce string `json:"nonce"`
			}
			_ = json.Unmarshal(b, &m)
			id := f.nonces[m.Nonce]
			if id == "" {
				f.nextID++
				id = fmt.Sprintf("7000%d", f.nextID)
				if m.Nonce != "" {
					f.nonces[m.Nonce] = id
				}
			}
			fmt.Fprintf(w, `{"id":"%s"}`, id)
		}
	case r.Method == "POST" && parts[0] == "interactions":
		if f.acked[parts[1]] {
			fail(400, 40060)
			return
		}
		f.acked[parts[1]] = true
		w.WriteHeader(204)
	case r.Method == "PATCH" && parts[0] == "webhooks" && parts[1] == appID:
		if !strict() {
			fail(400, 50035)
			return
		}
		fmt.Fprintf(w, `{"id":"msg-%s"}`, parts[2])
	default:
		fail(404, 0)
	}
}

// fits checks Discord's lengths of embeds.
func fits(list []json.RawMessage) bool {
	all := 0
	for _, raw := range list {
		var e struct {
			Title       string `json:"title"`
			Description string `json:"description"`
		}
		_ = json.Unmarshal(raw, &e)
		t, d := len(utf16.Encode([]rune(e.Title))), len(utf16.Encode([]rune(e.Description)))
		if t > 256 || d > 4096 || t+d == 0 {
			return false
		}
		all += t + d
	}
	return all <= 6000
}

// ---- gateway ------------------------------------------------------------------------

type peer struct {
	c  net.Conn
	br *bufio.Reader
	mu sync.Mutex
}

func (p *peer) frame(first byte, b []byte) {
	h := []byte{first}
	switch {
	case len(b) < 126:
		h = append(h, byte(len(b)))
	case len(b) <= 0xffff:
		h = binary.BigEndian.AppendUint16(append(h, 126), uint16(len(b)))
	default:
		h = binary.BigEndian.AppendUint64(append(h, 127), uint64(len(b)))
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	_, _ = p.c.Write(append(h, b...))
}

// send splits every message into two frames with a ping between them.
func (p *peer) send(b []byte) {
	p.frame(0x01, b[:len(b)/2])
	p.frame(0x89, []byte("hi"))
	p.frame(0x80, b[len(b)/2:])
}

func (p *peer) read() (op byte, b []byte, err error) {
	var h [2]byte
	if _, err = io.ReadFull(p.br, h[:]); err != nil {
		return
	}
	n := int(h[1] & 0x7f)
	if h[1]&0x80 == 0 || h[0]&0x80 == 0 || n == 127 {
		return 0, nil, fmt.Errorf("a client frame must be whole, masked and short")
	}
	if n == 126 {
		var e [2]byte
		if _, err = io.ReadFull(p.br, e[:]); err != nil {
			return
		}
		n = int(binary.BigEndian.Uint16(e[:]))
	}
	buf := make([]byte, 4+n)
	if _, err = io.ReadFull(p.br, buf); err != nil {
		return
	}
	b = buf[4:]
	for i := range b {
		b[i] ^= buf[i%4]
	}
	return h[0] & 0x0f, b, nil
}

func (f *fake) dispatch(name string, d []byte) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.seq++
	raw := []byte(fmt.Sprintf(`{"op":0,"t":"%s","s":%d,"d":%s}`, name, f.seq, d))
	f.events = append(f.events, sent{f.seq, raw})
	if f.conn != nil {
		f.conn.send(raw)
	}
}

func (f *fake) steer(_ http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.conn == nil {
		return
	}
	switch what := r.PathValue("what"); what {
	case "drop":
		f.conn.c.Close()
		f.conn = nil
	case "reconnect":
		f.conn.send([]byte(`{"op":7,"d":null}`))
	case "invalid":
		f.conn.send([]byte(`{"op":9,"d":false}`))
	case "beat":
		f.conn.send([]byte(`{"op":1,"d":null}`))
	default:
		var code uint16
		_, _ = fmt.Sscan(what, &code)
		f.conn.frame(0x88, binary.BigEndian.AppendUint16(nil, code))
	}
}

func (f *fake) gateway(w http.ResponseWriter, r *http.Request) {
	if r.URL.RawQuery != "v=10&encoding=json" {
		http.Error(w, "bad query", 400)
		return
	}
	c, rw, err := w.(http.Hijacker).Hijack()
	if err != nil {
		return
	}
	defer c.Close()
	sum := sha1.Sum([]byte(r.Header.Get("Sec-WebSocket-Key") + "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"))
	fmt.Fprintf(c, "HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Accept: %s\r\n\r\n", base64.StdEncoding.EncodeToString(sum[:]))
	p := &peer{c: c, br: rw.Reader}
	note := func(what string, d any) {
		b, _ := json.Marshal(d)
		f.calls = append(f.calls, call{Method: "GW", Path: what, Body: b})
	}
	p.send([]byte(fmt.Sprintf(`{"op":10,"d":{"heartbeat_interval":%d}}`, f.hello)))
	for {
		op, b, err := p.read()
		if err != nil {
			return
		}
		if op == 0x8 {
			f.mu.Lock()
			if len(b) >= 2 {
				note("closed", binary.BigEndian.Uint16(b))
			}
			f.mu.Unlock()
			return
		}
		if op != 0x1 {
			continue
		}
		var m struct {
			Op int `json:"op"`
			D  json.RawMessage
		}
		_ = json.Unmarshal(b, &m)
		var d struct {
			Token   string `json:"token"`
			Intents *int   `json:"intents"`
			Session string `json:"session_id"`
			Seq     int64  `json:"seq"`
		}
		f.mu.Lock()
		switch m.Op {
		case 1:
			f.beats++
			if f.modes["deaf"] > 0 {
				f.modes["deaf"]--
			} else {
				p.send([]byte(`{"op":11}`))
			}
		case 2:
			_ = json.Unmarshal(m.D, &d)
			if d.Token != f.token {
				p.frame(0x88, binary.BigEndian.AppendUint16(nil, 4004))
				break
			}
			note("identify", map[string]any{"intents": d.Intents})
			f.conn, f.seq, f.events = p, 1, nil
			p.send([]byte(fmt.Sprintf(`{"op":0,"t":"READY","s":1,"d":{"v":10,"session_id":"sess","resume_gateway_url":"ws://%s/gw","application":{"id":"%s"},"user":{"id":"%s","bot":true}}}`, f.base, appID, botID)))
		case 6:
			_ = json.Unmarshal(m.D, &d)
			note("resume", map[string]any{"seq": d.Seq, "session": d.Session})
			if d.Token != f.token || d.Session != "sess" {
				p.send([]byte(`{"op":9,"d":false}`))
				break
			}
			f.conn = p
			for _, e := range f.events {
				if e.seq > d.Seq {
					p.send(e.raw)
				}
			}
			f.seq++
			p.send([]byte(fmt.Sprintf(`{"op":0,"t":"RESUMED","s":%d,"d":{}}`, f.seq)))
		}
		f.mu.Unlock()
	}
}
