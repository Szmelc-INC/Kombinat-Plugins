package co

import (
	"bytes"
	"context"
	"crypto/tls"
	"io"
	"net"
	"net/http"
	"os"
	"strings"
	"sync"
	"testing"
	"time"
)

func config(t *testing.T) Config {
	t.Helper()
	t.Setenv("KOMBINAT_CONFIG", "")
	c, err := loadConfig()
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// side is one instance with a store of its own.
type side struct {
	c  Config
	s  Store
	id *Identity
}

func newSide(t *testing.T) *side {
	t.Helper()
	c := config(t)
	t.Setenv("KOMBINAT_DATA", t.TempDir())
	s, err := openStore()
	if err != nil {
		t.Fatal(err)
	}
	id, err := s.identity()
	if err != nil {
		t.Fatal(err)
	}
	return &side{c, s, id}
}

func (a *side) pair(t *testing.T, b *side, address string) {
	t.Helper()
	p := &Peer{ID: b.id.Fingerprint, Name: "other", Address: address, Allow: Allow{Messages: true, Goals: "edit"}}
	if err := writeFile(a.s.peerFile(p.ID), p); err != nil {
		t.Fatal(err)
	}
}

func (a *side) say(t *testing.T, to *side, text string) {
	t.Helper()
	if err := a.s.change(to.id.Fingerprint, func(p *Peer) (bool, error) {
		p.add(Message{Mine: true, By: byHuman, Text: text, Written: time.Now(), State: waiting, Seq: p.nextSeq()})
		return true, nil
	}); err != nil {
		t.Fatal(err)
	}
}

func (a *side) of(t *testing.T, b *side) *Peer {
	t.Helper()
	p, err := a.s.peer(b.id.Fingerprint)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// open serves a side on a free loopback port and gives the address.
func (a *side) open(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	h := &host{c: a.c, s: a.s, id: a.id, told: func(*Peer, news) {}, stranger: func() {}}
	srv := h.server()
	go func() { _ = srv.Serve(h.listener(ln)) }()
	t.Cleanup(func() { srv.Close() })
	return ln.Addr().String()
}

func (a *side) talk(t *testing.T, b *side) error {
	t.Helper()
	_, _, err := talk(t.Context(), a.c, a.s, a.id, b.id.Fingerprint)
	return err
}

func wantTrouble(t *testing.T, err error, code string) {
	t.Helper()
	if got, _ := err.(trouble); got.code != code {
		t.Fatalf("got %v (%q), want %s", err, got.code, code)
	}
}

func TestBothWaysOverOneConnection(t *testing.T) {
	a, b := newSide(t), newSide(t)
	at := b.open(t)
	a.pair(t, b, at)
	wantTrouble(t, a.talk(t, b), notAccepted) // paired on one side only
	b.pair(t, a, "")
	a.say(t, b, "<hello> \"you\"")
	b.say(t, a, "hello back")
	if err := a.talk(t, b); err != nil {
		t.Fatal(err)
	}
	for _, p := range []*Peer{a.of(t, b), b.of(t, a)} {
		if len(p.Messages) != 2 || p.waits() != 0 || p.unread() != 1 || p.Problem != "" {
			t.Fatalf("after one contact: %+v", p)
		}
	}
	// The longest message fits, whatever its characters.
	a.c.Limits.MessageBytes, b.c.Limits.MessageBytes = 65536, 65536
	a.say(t, b, strings.Repeat("\"<", 32768))
	a.say(t, b, "after it")
	if err := a.talk(t, b); err != nil {
		t.Fatal(err)
	}
	if p := a.of(t, b); p.waits() != 0 {
		t.Fatalf("still waiting: %d", p.waits())
	}
}

func TestKeys(t *testing.T) {
	a, b, stranger := newSide(t), newSide(t), newSide(t)
	at := b.open(t)
	b.pair(t, a, "")
	// a key b never paired
	stranger.pair(t, b, at)
	stranger.say(t, b, "let me in")
	wantTrouble(t, stranger.talk(t, b), notAccepted)
	// somebody else answers at b's address
	a.pair(t, stranger, at)
	a.say(t, stranger, "secret")
	wantTrouble(t, a.talk(t, stranger), wrongKey)
	if n := len(b.of(t, a).Messages); n != 0 {
		t.Fatalf("%d messages came through", n)
	}
	// no key at all, an older TLS, and no TLS
	for name, cfg := range map[string]*tls.Config{"no key": {InsecureSkipVerify: true}, "tls 1.2": {InsecureSkipVerify: true, MaxVersion: tls.VersionTLS12, Certificates: []tls.Certificate{a.id.cert}}} {
		client := &http.Client{Transport: &http.Transport{TLSClientConfig: cfg}}
		if res, err := client.Post("https://"+at+exchangePath, "application/json", strings.NewReader("{}")); err == nil {
			res.Body.Close()
			t.Fatalf("%s: got %s", name, res.Status)
		}
	}
	if res, err := http.Post("http://"+at+exchangePath, "application/json", strings.NewReader("{}")); err == nil {
		res.Body.Close()
		if res.StatusCode == http.StatusOK {
			t.Fatal("plain HTTP was answered")
		}
	}
}

func TestRemovedAtOnce(t *testing.T) {
	a, b := newSide(t), newSide(t)
	a.pair(t, b, b.open(t))
	b.pair(t, a, "")
	if err := a.talk(t, b); err != nil {
		t.Fatal(err)
	}
	unlock, _ := b.s.lock()
	_ = os.Remove(b.s.peerFile(a.id.Fingerprint))
	unlock()
	a.say(t, b, "still there?")
	wantTrouble(t, a.talk(t, b), notAccepted)
	if b.s.knows(a.id.Fingerprint) || a.of(t, b).waits() != 1 {
		t.Fatal("the removed peer came back, or its message was called delivered")
	}
	// removed while a request is under way: nothing is written for it
	err := b.s.change(a.id.Fingerprint, func(*Peer) (bool, error) { return true, nil })
	if codeOf(err) != "not_found" || b.s.knows(a.id.Fingerprint) {
		t.Fatalf("a removed peer was written again: %v", err)
	}
}

// A recording of a whole connection, sent again byte for byte, does nothing.
func TestRecordedTraffic(t *testing.T) {
	a, b := newSide(t), newSide(t)
	at := b.open(t)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	var mu sync.Mutex
	var tape bytes.Buffer
	go func() {
		for {
			in, err := ln.Accept()
			if err != nil {
				return
			}
			out, err := net.Dial("tcp", at)
			if err != nil {
				return
			}
			go func() { _, _ = io.Copy(in, out); in.Close() }()
			go func() {
				buf := make([]byte, 4096)
				for {
					n, err := in.Read(buf)
					mu.Lock()
					tape.Write(buf[:n])
					mu.Unlock()
					_, _ = out.Write(buf[:n])
					if err != nil {
						out.Close()
						return
					}
				}
			}()
		}
	}()
	a.pair(t, b, ln.Addr().String())
	b.pair(t, a, "")
	a.say(t, b, "only once, in secret")
	if err := a.talk(t, b); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	sent := bytes.Clone(tape.Bytes())
	mu.Unlock()
	if len(sent) == 0 || bytes.Contains(sent, []byte("only once")) || bytes.Contains(sent, []byte(exchangePath)) {
		t.Fatal("the recording is empty or readable")
	}
	conn, err := net.Dial("tcp", at)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(10 * time.Second))
	_, _ = conn.Write(sent)
	got, _ := io.ReadAll(conn)
	if bytes.Contains(got, []byte("200 OK")) || len(b.of(t, a).Messages) != 1 {
		t.Fatal("a recording was taken")
	}
}

func TestSizeAndRate(t *testing.T) {
	a, b := newSide(t), newSide(t)
	b.c.Limits.RequestsPerMinute = 10
	at := b.open(t)
	a.pair(t, b, at)
	b.pair(t, a, "")
	p := a.of(t, b)
	_, err := a.id.post(t.Context(), p, Doc{Items: []Item{{Seq: 1, Kind: "message", By: byHuman, Text: strings.Repeat("x", maxBody)}}})
	wantTrouble(t, err, badAnswer) // 413: nothing of it is read
	out, err := a.id.post(t.Context(), p, Doc{Items: []Item{{Seq: 2, Kind: "message", By: byHuman, Text: strings.Repeat("x", b.c.Limits.MessageBytes+1)}}})
	if err != nil || out.Verdicts[0] != (Verdict{2, "no", "too_long"}) {
		t.Fatalf("too long: %v %v", out, err)
	}
	for range 8 {
		if _, err := a.id.post(t.Context(), p, Doc{}); err != nil {
			t.Fatal(err)
		}
	}
	_, err = a.id.post(t.Context(), p, Doc{})
	wantTrouble(t, err, busy)
	if n := len(b.of(t, a).Messages); n != 0 {
		t.Fatalf("%d messages kept", n)
	}
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	p.Address = "127.0.0.1:1"
	_, err = a.id.post(ctx, p, Doc{})
	wantTrouble(t, err, unreachable)
}

func TestAcceptOnce(t *testing.T) {
	c, now := config(t), time.Now().UTC()
	c.Limits.ItemsPerHour = 3
	p := &Peer{ID: "bb", Allow: Allow{Messages: true, Goals: "edit"}}
	msg := func(seq int64, by, text string) Item { return Item{Seq: seq, Kind: "message", By: by, Text: text} }
	for _, x := range []struct {
		it   Item
		want string
		kept int
	}{
		{msg(5, byHuman, "one"), "ok", 1},
		{msg(5, byHuman, "one"), "ok", 1},   // a repeat is confirmed and not taken again
		{msg(4, byHuman, "older"), "ok", 1}, // so is an older number
		{msg(6, byAgent, "from an agent"), "no", 1},
		{msg(6, byHuman, "now a human"), "no", 1}, // the first answer stands
		{msg(7, byHuman, "two"), "ok", 2},
		{msg(8, byHuman, "three"), "later", 2}, // three in this hour
		{msg(-1, byHuman, "bad"), "no", 2},
	} {
		v, _, _ := p.accept(c, "aa", []Item{x.it}, now)
		if v[0].Say != x.want || len(p.Messages) != x.kept {
			t.Fatalf("%+v: %+v, %d kept", x.it, v, len(p.Messages))
		}
	}
	if v, _, _ := p.accept(c, "aa", []Item{msg(8, byHuman, "three"), msg(9, byHuman, "four")}, now.Add(time.Hour)); v[1].Say != "ok" || len(p.Messages) != 4 {
		t.Fatalf("an hour later: %+v", v)
	}
	p.Allow.TheirAgents = true
	c.Limits.ItemsPerHour = 100
	p.accept(c, "aa", []Item{msg(10, "root", "x\x1b[2J\u202e\U000e0041y")}, now)
	if m := p.Messages[len(p.Messages)-1]; m.By != byAgent || m.Text != "x[2Jy" {
		t.Fatalf("an unknown writer or invisible text: %+v", m)
	}
	p.Allow.Messages = false
	if v, _, _ := p.accept(c, "aa", []Item{msg(11, byHuman, "no")}, now); v[0].Why != "messages_off" {
		t.Fatalf("messages off: %+v", v)
	}
}

func TestGoalsMeet(t *testing.T) {
	c, now := config(t), time.Now().UTC()
	open := Allow{Messages: true, Goals: "edit"}
	const id = "0123456789abcdef"
	a, b := &Peer{ID: "bb", Allow: open}, &Peer{ID: "aa", Allow: open} // a's view of bb, b's view of aa
	set := func(p *Peer, title string) {
		g := p.goal(id)
		if g == nil {
			p.Goals = append(p.Goals, Goal{ID: id, State: "open"})
			g = p.goal(id)
		}
		g.Title, g.Version, g.Mine, g.By, g.Seq = title, g.Version+1, true, byHuman, p.nextSeq()
	}
	exchange := func() {
		for range 3 {
			va, _, _ := b.accept(c, "bb", a.outgoing(), now)
			vb, _, _ := a.accept(c, "aa", b.outgoing(), now)
			a.settle(va)
			b.settle(vb)
		}
	}
	same := func(title string) {
		t.Helper()
		if x, y := a.goal(id), b.goal(id); x == nil || y == nil || x.Title != title || y.Title != title || x.Version != y.Version || a.waits()+b.waits() != 0 {
			t.Fatalf("want %q on both sides: %+v %+v", title, x, y)
		}
	}
	set(a, "first")
	a.goal(id).Owner = "me"
	exchange()
	same("first")
	if b.goal(id).Owner != "them" {
		t.Fatalf("the owner: %+v", b.goal(id))
	}
	// both change it while apart: the same one wins on both sides
	set(a, "from a")
	set(b, "from b")
	exchange()
	same("from b")
	// b only lets a look: a's change is refused and a gets b's text back
	b.Allow.Goals = "see"
	set(a, "against the rule")
	exchange()
	same("from b")
	b.Allow.Goals = "off"
	set(a, "nobody listens")
	exchange()
	if a.goal(id).Why != "goals_off" || b.goal(id).Title != "from b" {
		t.Fatalf("goals off: %+v %+v", a.goal(id), b.goal(id))
	}
	b.Allow.Goals = "edit"
	for _, it := range []Item{
		{Kind: "goal", Goal: "../../x", Title: "t", State: "open", Version: 1},
		{Kind: "goal", Goal: id, Title: "t", State: "run", Version: 9},
		{Kind: "goal", Goal: id, Title: "t", State: "open", Owner: "root", Version: 9},
		{Kind: "goal", Goal: id, Title: "t", State: "open", Version: maxVersion + 1},
		{Kind: "command", Text: "ls"},
	} {
		it.Seq = b.InSeq + 1
		if v, _, _ := b.accept(c, "bb", []Item{it}, now); v[0].Why != "invalid" {
			t.Fatalf("%+v was taken: %+v", it, v)
		}
	}
	for i := range maxGoals + 5 {
		b.Goals = append(b.Goals[:min(len(b.Goals), maxGoals)], Goal{ID: newID(), State: "open", Title: "x", Version: int64(i + 1)})
	}
	b.Goals = b.Goals[:maxGoals]
	if b.roomForGoal() {
		t.Fatal("a full list of open goals has no room")
	}
	b.Goals[7].State = "done"
	if !b.roomForGoal() || len(b.Goals) != maxGoals-1 {
		t.Fatal("an ended goal makes room")
	}
}

func TestPrune(t *testing.T) {
	p := &Peer{}
	for i := range 60 {
		p.add(Message{Mine: i == 0, State: map[bool]string{true: waiting, false: received}[i == 0], Text: "x"})
	}
	if p.prune(50); len(p.Messages) != 50 || p.Messages[0].State != waiting || p.Messages[49].N != 60 {
		t.Fatalf("kept %d, first %+v", len(p.Messages), p.Messages[0])
	}
}

func TestCardsAndAddresses(t *testing.T) {
	c := config(t)
	fp := strings.Repeat("ab", 32)
	c.Listen.Enabled = true
	if got := c.card(fp); got != "kombinat-coop:1:"+fp {
		t.Fatalf("a loopback address is on the card: %s", got)
	}
	c.Listen.Address = "100.64.0.7"
	if id, at, err := readCard(" " + c.card(fp) + "\n"); err != nil || id != fp || at != "100.64.0.7:2145" {
		t.Fatalf("%s %s %v", id, at, err)
	}
	for _, bad := range []string{"", "kombinat-coop:2:" + fp, "kombinat-coop:1:" + fp[1:], "kombinat-coop:1:" + fp + "@host", "kombinat-coop:1:" + fp + "@0.0.0.0:1", "kombinat-coop:1:" + fp + "@a/b:1"} {
		if _, _, err := readCard(bad); err == nil {
			t.Fatalf("%q was read", bad)
		}
	}
	for _, bad := range []string{`{"listen":{"address":"0.0.0.0"}}`, `{"listen":{"address":"::"}}`, `{"listen":{"address":"my-host"}}`, `{"limits":{"message_bytes":1}}`} {
		t.Setenv("KOMBINAT_CONFIG", bad)
		if _, err := loadConfig(); codeOf(err) != "config" {
			t.Fatalf("%s: %v", bad, err)
		}
	}
}
