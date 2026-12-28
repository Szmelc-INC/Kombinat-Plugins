package co

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"time"
)

const (
	byHuman = "human"
	byAgent = "agent"

	waiting   = "waiting"   // written here, not yet with the peer
	delivered = "delivered" // the peer's instance has it
	refused   = "refused"   // the peer's instance does not take it
	received  = "received"

	maxPeers   = 20
	maxWaiting = 200
	maxGoals   = 200
	maxTitle   = 200
	maxText    = 2 << 20 // bytes of text kept per peer
)

// Allow is what the human permits one peer.
type Allow struct {
	Messages     bool   `json:"messages"`       // take messages from them
	TheirAgents  bool   `json:"their_agents"`   // also what their agents write
	Goals        string `json:"goals"`          // off, see or edit
	MyAgentsRead bool   `json:"my_agents_read"` // agents here may read this peer's messages and goals
}

// Message is one message, in either direction.
type Message struct {
	N       int64     `json:"n"`
	Mine    bool      `json:"mine"`
	By      string    `json:"by"`
	Text    string    `json:"text"`
	Written time.Time `json:"written"`
	At      time.Time `json:"at"` // when it was written or received here
	State   string    `json:"state"`
	Why     string    `json:"why,omitempty"`
	Read    bool      `json:"read"`
	Seq     int64     `json:"seq,omitempty"`
}

// Goal is one line of the shared list. The higher version wins on both sides.
type Goal struct {
	ID      string    `json:"id"`
	Title   string    `json:"title"`
	State   string    `json:"state"`
	Owner   string    `json:"owner"` // me, them or ""
	Version int64     `json:"version"`
	Mine    bool      `json:"mine"` // the last change was made here
	By      string    `json:"by"`
	Changed time.Time `json:"changed"`
	Why     string    `json:"why,omitempty"` // why the peer did not take it
	Seq     int64     `json:"seq,omitempty"` // set while a change waits to be sent
}

type mark struct {
	Seq int64  `json:"seq"`
	Why string `json:"why"`
}

// Peer is everything kept about one paired instance: peers/FINGERPRINT.json.
type Peer struct {
	ID       string    `json:"id"`
	Name     string    `json:"name"` // given here, never by the peer
	Address  string    `json:"address"`
	Paired   time.Time `json:"paired"`
	Allow    Allow     `json:"allow"`
	Contact  time.Time `json:"contact"`
	Problem  string    `json:"problem"` // why the last try to connect failed
	OutSeq   int64     `json:"out_seq"`
	InSeq    int64     `json:"in_seq"`  // the newest item taken from the peer
	Refused  []mark    `json:"refused"` // the newest items not taken
	LastN    int64     `json:"last_n"`
	Hour     time.Time `json:"hour"`
	HourUsed int       `json:"hour_used"`
	Messages []Message `json:"messages"`
	Goals    []Goal    `json:"goals"`
}

// nextSeq numbers what is sent. It follows the clock, so a side that was
// paired anew or restored from a copy still counts on, not back.
func (p *Peer) nextSeq() int64 {
	p.OutSeq = max(p.OutSeq+1, time.Now().UnixMicro())
	return p.OutSeq
}

func (p *Peer) add(m Message) *Message {
	p.LastN++
	m.N = p.LastN
	p.Messages = append(p.Messages, m)
	return &p.Messages[len(p.Messages)-1]
}

func (p *Peer) waits() (n int) {
	for _, m := range p.Messages {
		if m.State == waiting {
			n++
		}
	}
	for _, g := range p.Goals {
		if g.Seq > 0 && p.Allow.Goals != "off" {
			n++
		}
	}
	return
}

func (p *Peer) unread() (n int) {
	for _, m := range p.Messages {
		if !m.Mine && !m.Read {
			n++
		}
	}
	return
}

func (p *Peer) prune(keep int) {
	size := 0
	for _, m := range p.Messages {
		size += len(m.Text)
	}
	left := len(p.Messages)
	p.Messages = slices.DeleteFunc(p.Messages, func(m Message) bool {
		if (left <= keep && size <= maxText) || m.State == waiting {
			return false
		}
		left--
		size -= len(m.Text)
		return true
	})
}

// roomForGoal makes place for one more goal by forgetting the oldest ended one.
func (p *Peer) roomForGoal() bool {
	if len(p.Goals) < maxGoals {
		return true
	}
	old := -1
	for i, g := range p.Goals {
		if (g.State == "done" || g.State == "dropped") && g.Seq == 0 && (old < 0 || g.Changed.Before(p.Goals[old].Changed)) {
			old = i
		}
	}
	if old < 0 {
		return false
	}
	p.Goals = slices.Delete(p.Goals, old, old+1)
	return true
}

func (p *Peer) goal(id string) *Goal {
	i := slices.IndexFunc(p.Goals, func(g Goal) bool { return g.ID == id })
	if i < 0 {
		return nil
	}
	return &p.Goals[i]
}

// Store is KOMBINAT_DATA: identity.json, peers/FINGERPRINT.json, service.json and a lock.
type Store struct{ dir string }

func openStore() (Store, error) {
	dir := os.Getenv("KOMBINAT_DATA")
	if dir == "" {
		return Store{}, fail("config", "KOMBINAT_DATA must name the module's data directory: run through kombinat")
	}
	s := Store{dir}
	return s, os.MkdirAll(s.path("peers"), 0o700)
}

func (s Store) path(parts ...string) string {
	return filepath.Join(append([]string{s.dir}, parts...)...)
}

func (s Store) lock() (func(), error) {
	f, err := os.OpenFile(s.path("lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	for {
		err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX)
		if !errors.Is(err, syscall.EINTR) {
			break
		}
	}
	if err != nil {
		f.Close()
		return nil, err
	}
	return func() { f.Close() }, nil
}

func writeFile(name string, v any) error {
	raw, err := json.Marshal(v)
	if err != nil {
		return err
	}
	tmp := name + ".new"
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	_, err = f.Write(raw)
	if err == nil {
		err = f.Sync() // the peer forgets what this side said it has
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	return os.Rename(tmp, name)
}

var idShape = regexp.MustCompile(`^[0-9a-f]{64}$`)

func (s Store) peerFile(id string) string { return s.path("peers", id+".json") }

// knows reports whether a key is paired right now.
func (s Store) knows(id string) bool {
	if !idShape.MatchString(id) {
		return false
	}
	_, err := os.Stat(s.peerFile(id))
	return err == nil
}

func (s Store) peer(id string) (*Peer, error) {
	if !idShape.MatchString(id) {
		return nil, fail("not_found", "no such peer")
	}
	raw, err := os.ReadFile(s.peerFile(id))
	if errors.Is(err, os.ErrNotExist) {
		return nil, fail("not_found", "no such peer")
	}
	if err != nil {
		return nil, err
	}
	var p Peer
	if err := json.Unmarshal(raw, &p); err != nil || p.ID != id {
		return nil, fail("internal", "the file of peer %s cannot be read", id[:12])
	}
	return &p, nil
}

func (s Store) peers() ([]*Peer, error) {
	list, err := os.ReadDir(s.path("peers"))
	if err != nil {
		return nil, err
	}
	all := []*Peer{}
	for _, e := range list {
		id, ok := strings.CutSuffix(e.Name(), ".json")
		if !ok {
			continue
		}
		p, err := s.peer(id)
		if codeOf(err) == "not_found" && err != nil {
			continue // removed meanwhile
		}
		if err != nil {
			return nil, err
		}
		all = append(all, p)
	}
	slices.SortFunc(all, func(a, b *Peer) int { return strings.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name)) })
	return all, nil
}

func (s Store) named(name string) (*Peer, error) {
	all, err := s.peers()
	if err != nil {
		return nil, err
	}
	for _, p := range all {
		if strings.EqualFold(p.Name, strings.TrimSpace(name)) {
			return p, nil
		}
	}
	return nil, fail("not_found", "no peer named %q; status lists them", cut(oneLine(name), 60))
}

// change runs fn on one peer under the lock. A peer that was removed in the
// meantime stays removed. fn answers whether there is something to save.
func (s Store) change(id string, fn func(*Peer) (bool, error)) error {
	unlock, err := s.lock()
	if err != nil {
		return err
	}
	defer unlock()
	p, err := s.peer(id)
	if err != nil {
		return err
	}
	dirty, err := fn(p)
	if err != nil || !dirty {
		return err
	}
	return writeFile(s.peerFile(id), p)
}

// wake tells the connection service that something waits to be sent.
func (s Store) wake() {
	_ = os.WriteFile(s.path("wake"), []byte(time.Now().Format(time.RFC3339Nano)), 0o600)
}

func (s Store) woken() string {
	raw, _ := os.ReadFile(s.path("wake"))
	return string(raw)
}

// Service is what the running connection service says about itself.
type Service struct {
	Running bool      `json:"running"`
	Listen  string    `json:"listen"` // the open address, "" = none
	Problem string    `json:"problem"`
	At      time.Time `json:"at"`
}

func (s Store) service() Service {
	var v Service
	raw, err := os.ReadFile(s.path("service.json"))
	if err != nil || json.Unmarshal(raw, &v) != nil || time.Since(v.At) > 30*time.Second {
		return Service{}
	}
	return v
}
