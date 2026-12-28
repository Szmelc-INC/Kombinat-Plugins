package co

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"sync"
	"time"
)

// The link is HTTP over TLS 1.3 with a certificate on both sides. Each side
// pins the other's public key, so there is no certificate authority, no
// password and no token, and encryption, authentication and the refusal of
// recorded traffic are those of the standard library's TLS.

const exchangePath = "/coop/1/exchange"

var errStranger = errors.New("this key is not paired")

func (id *Identity) tls(known func(fp string) error) *tls.Config {
	return &tls.Config{
		MinVersion:             tls.VersionTLS13,
		Certificates:           []tls.Certificate{id.cert},
		NextProtos:             []string{"http/1.1"},
		SessionTicketsDisabled: true, // every connection proves its key anew
		VerifyConnection: func(cs tls.ConnectionState) error {
			if len(cs.PeerCertificates) == 0 {
				return errStranger
			}
			return known(fingerprint(cs.PeerCertificates[0]))
		},
	}
}

// ---- the side that listens -------------------------------------------------------------

// host answers the peers that connect.
type host struct {
	c        Config
	s        Store
	id       *Identity
	told     func(p *Peer, n news)
	stranger func()

	mu    sync.Mutex
	used  map[string]int
	since time.Time
}

func (h *host) server() *http.Server {
	mux := http.NewServeMux()
	mux.HandleFunc("POST "+exchangePath, h.exchange)
	srv := &http.Server{Handler: mux, ReadTimeout: 15 * time.Second, WriteTimeout: 30 * time.Second, MaxHeaderBytes: 8 << 10, ErrorLog: quiet}
	srv.SetKeepAlivesEnabled(false) // a removed peer has no old connection to go on with
	return srv
}

// listener is the port with its limits, before a byte is read from anyone.
func (h *host) listener(ln net.Listener) net.Listener {
	cfg := h.id.tls(func(fp string) error {
		if h.s.knows(fp) {
			return nil
		}
		h.stranger()
		return errStranger
	})
	cfg.ClientAuth = tls.RequireAnyClientCert // which one, VerifyConnection decides
	return tls.NewListener(&gate{Listener: ln, open: map[string]int{}}, cfg)
}

// allow counts the requests of one peer in the running minute.
func (h *host) allow(fp string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	if time.Since(h.since) >= time.Minute {
		h.since, h.used = time.Now(), map[string]int{}
	}
	h.used[fp]++
	return h.used[fp] <= h.c.Limits.RequestsPerMinute
}

func (h *host) exchange(w http.ResponseWriter, r *http.Request) {
	if r.TLS == nil || len(r.TLS.PeerCertificates) == 0 {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	fp := fingerprint(r.TLS.PeerCertificates[0])
	if !h.s.knows(fp) {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	if !h.allow(fp) {
		http.Error(w, "too many requests", http.StatusTooManyRequests)
		return
	}
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxBody))
	if err != nil {
		http.Error(w, "too large", http.StatusRequestEntityTooLarge)
		return
	}
	var in, out Doc
	if json.Unmarshal(raw, &in) != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	var n news
	var who *Peer
	err = h.s.change(fp, func(p *Peer) (bool, error) {
		dirty := n.take(h.c, h.id.Fingerprint, p, in, &out)
		out.Items = p.outgoing()
		who = p
		return p.contacted(false) || dirty, nil
	})
	switch {
	case codeOf(err) == "not_found" && err != nil:
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	case err != nil:
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	h.told(who, n)
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(encode(out))
}

// news is what one contact changed.
type news struct {
	messages, goals, sent, turnedDown int
	first                             bool // the first unread message since the human last looked
	later                             bool
	back                              bool // the peer answers again after a problem
}

func (n news) any() bool { return n.messages+n.goals+n.sent+n.turnedDown > 0 || n.back }

// take works through what the peer sent; out gets the verdicts.
func (n *news) take(c Config, me string, p *Peer, in Doc, out *Doc) (dirty bool) {
	calm := p.unread() == 0
	last, refusals := p.InSeq, len(p.Refused)
	sent, down := p.settle(in.Verdicts)
	verdicts, messages, goals := p.accept(c, me, in.Items, time.Now().UTC())
	out.Verdicts = verdicts
	n.messages += messages
	n.goals += goals
	n.sent += sent
	n.turnedDown += down
	n.first = n.first || (calm && messages > 0)
	for _, v := range append(verdicts, in.Verdicts...) {
		n.later = n.later || v.Say == "later"
	}
	return sent+down+messages+goals > 0 || p.InSeq != last || len(p.Refused) != refusals
}

// contacted notes that the peer is there, on the disk at most once a minute.
// Only a connection made from here ends the problem of connecting from here.
func (p *Peer) contacted(fromHere bool) bool {
	ends := fromHere && p.Problem != ""
	if ago := time.Since(p.Contact); !ends && ago >= 0 && ago < time.Minute {
		return false
	}
	p.Contact = time.Now().UTC()
	if ends {
		p.Problem = ""
	}
	return true
}

// gate limits open connections, all of them and those of one address.
type gate struct {
	net.Listener
	mu   sync.Mutex
	open map[string]int
	all  int
}

const (
	maxOpen     = 32
	maxOpenFrom = 8
)

func (g *gate) Accept() (net.Conn, error) {
	for {
		conn, err := g.Listener.Accept()
		if err != nil {
			return nil, err
		}
		from, _, _ := net.SplitHostPort(conn.RemoteAddr().String())
		g.mu.Lock()
		ok := g.all < maxOpen && g.open[from] < maxOpenFrom
		if ok {
			g.all++
			g.open[from]++
		}
		g.mu.Unlock()
		if !ok {
			conn.Close()
			continue
		}
		return &counted{Conn: conn, done: sync.OnceFunc(func() {
			g.mu.Lock()
			defer g.mu.Unlock()
			g.all--
			if g.open[from]--; g.open[from] == 0 {
				delete(g.open, from)
			}
		})}, nil
	}
}

type counted struct {
	net.Conn
	done func()
}

func (c *counted) Close() error {
	c.done()
	return c.Conn.Close()
}

// ---- the side that connects --------------------------------------------------------------

// Problems of a connection, a closed list for the page and the CLI.
const (
	unreachable = "unreachable"
	wrongKey    = "wrong_key"
	notAccepted = "not_accepted"
	busy        = "busy"
	badAnswer   = "bad_answer"
)

type trouble struct{ code string }

func (t trouble) Error() string { return problems[t.code] }

var problems = map[string]string{
	unreachable: "it does not answer",
	wrongKey:    "another key answers at this address: not the instance you paired with",
	notAccepted: "it does not accept this instance: not paired there yet, or removed",
	busy:        "it was asked too often and answers again in a minute",
	badAnswer:   "its answer cannot be read",
}

// post sends one document to a peer over a connection of its own.
func (id *Identity) post(ctx context.Context, p *Peer, doc Doc) (Doc, error) {
	var out Doc
	shaken := false
	cfg := id.tls(func(fp string) error {
		if fp != p.ID {
			return errStranger
		}
		shaken = true
		return nil
	})
	cfg.ServerName = certName
	// There is no authority to ask: the pinned key above is the whole check, and it runs for every connection.
	cfg.InsecureSkipVerify = true
	client := &http.Client{
		Transport:     &http.Transport{TLSClientConfig: cfg, TLSHandshakeTimeout: 10 * time.Second, DisableKeepAlives: true, MaxResponseHeaderBytes: 8 << 10},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://"+p.Address+exchangePath, bytes.NewReader(encode(doc)))
	if err != nil {
		return out, trouble{unreachable}
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", certName)
	res, err := client.Do(req)
	if err != nil {
		var timeout net.Error
		switch {
		case errors.Is(err, errStranger):
			return out, trouble{wrongKey}
		case !shaken || ctx.Err() != nil || (errors.As(err, &timeout) && timeout.Timeout()):
			return out, trouble{unreachable}
		}
		return out, trouble{notAccepted} // the other side hangs up on a key it does not know
	}
	defer res.Body.Close()
	switch res.StatusCode {
	case http.StatusOK:
	case http.StatusForbidden:
		return out, trouble{notAccepted}
	case http.StatusTooManyRequests:
		return out, trouble{busy}
	default:
		return out, trouble{badAnswer}
	}
	body, err := io.ReadAll(io.LimitReader(res.Body, maxBody+1))
	if err != nil || len(body) > maxBody || json.Unmarshal(body, &out) != nil {
		return out, trouble{badAnswer}
	}
	return out, nil
}

// talk hands over what waits and takes what the peer has, until both are through.
func talk(ctx context.Context, c Config, s Store, id *Identity, fp string) (*Peer, news, error) {
	var n news
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	p, err := s.peer(fp)
	if err != nil {
		return nil, n, err
	}
	if p.Address == "" {
		return p, n, fail("invalid", "%s has no address here: they connect to you, or you set one", p.Name)
	}
	req := Doc{Verdicts: []Verdict{}, Items: p.outgoing()}
	for range 10 {
		var res, next Doc
		if res, err = id.post(ctx, p, req); err != nil {
			break
		}
		err = s.change(fp, func(now *Peer) (bool, error) {
			n.back = n.back || (now.Problem != "" && now.Problem != busy)
			dirty := n.take(c, id.Fingerprint, now, res, &next)
			next.Items = now.outgoing()
			p = now
			return now.contacted(true) || dirty, nil
		})
		if err != nil {
			return p, n, err
		}
		if n.later {
			next.Items = []Item{} // whoever is full gets no more now
		}
		if len(next.Verdicts)+len(next.Items) == 0 {
			return p, n, nil
		}
		req = next
		if n.later && len(res.Items) == 0 {
			return p, n, nil
		}
	}
	var t trouble
	if errors.As(err, &t) {
		cerr := s.change(fp, func(now *Peer) (bool, error) {
			if now.Address != p.Address {
				return false, nil // the human changed it meanwhile
			}
			dirty := now.Problem != t.code
			now.Problem, p = t.code, now
			return dirty, nil
		})
		if cerr != nil {
			err = cerr
		}
	}
	return p, n, err
}
