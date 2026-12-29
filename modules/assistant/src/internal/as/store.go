package as

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"time"
)

// States of a turn, and how far a pending one is.
const (
	turnPending = "pending"
	turnDone    = "done"
	turnFailed  = "failed"

	stageNew     = ""
	stageSending = "sending" // the job may or may not exist
	stageSent    = "sent"
)

// States of an action. confirmed and running are this module's own: callers see proposed with a result.
const (
	actProposed  = "proposed"
	actConfirmed = "confirmed"
	actRunning   = "running"
	actDone      = "done"
	actFailed    = "failed"
	actRejected  = "rejected"
	actExpired   = "expired"
)

// Action is one change the model proposed and this module put into words.
type Action struct {
	ID      string          `json:"id"`
	Kind    string          `json:"kind"`
	Args    json.RawMessage `json:"args"`
	Title   string          `json:"title"`
	Details string          `json:"details"`
	Risk    string          `json:"risk"`
	State   string          `json:"state"`
	Result  string          `json:"result"`
	Digest  string          `json:"digest"`
	Expires string          `json:"expires"`
	// Seen is a hash of what the action works on, as it was when it was proposed.
	Seen string `json:"seen"`
	By   string `json:"by,omitempty"` // who confirmed or rejected it
}

// Turn is one sentence of the human and what came of it.
type Turn struct {
	ID       string    `json:"id"`
	Text     string    `json:"text"`
	Locale   string    `json:"locale"`
	By       string    `json:"by"`
	Remote   bool      `json:"remote,omitempty"` // answered with the short lists of remote.*
	State    string    `json:"state"`
	Stage    string    `json:"stage,omitempty"`
	Job      int64     `json:"job,omitempty"`
	Round    int       `json:"round,omitempty"` // 1: the job that answers with what was looked up
	Answer   string    `json:"answer"`          // while pending: what of it can be read already, and speech likewise
	Speech   string    `json:"speech"`
	Problem  string    `json:"problem"`
	Actions  []*Action `json:"actions"`
	Created  string    `json:"created_at"`
	Deadline string    `json:"deadline"`
}

// Talk is one conversation, a file of its own, so that forgetting it leaves nothing here.
type Talk struct {
	Name    string  `json:"name"`
	Updated string  `json:"updated_at"`
	Turns   []*Turn `json:"turns"`
}

func now() string { return stamp(time.Now()) }

func stamp(t time.Time) string { return t.UTC().Format(time.RFC3339) }

// past reports whether the stamp s is over; one that cannot be read is.
func past(s string) bool {
	t, err := time.Parse(time.RFC3339, s)
	return err != nil || time.Now().After(t)
}

func (t *Talk) turn(id string) *Turn {
	for _, x := range t.Turns {
		if x.ID == id {
			return x
		}
	}
	return nil
}

func (t *Talk) action(id string) (*Turn, *Action) {
	for _, x := range t.Turns {
		for _, a := range x.Actions {
			if a.ID == id {
				return x, a
			}
		}
	}
	return nil, nil
}

// overdue fails a pending turn nobody will answer any more. The grace lets the engine say why itself.
func (x *Turn) overdue() {
	t, err := time.Parse(time.RFC3339, x.Deadline)
	if x.State == turnPending && (err != nil || time.Since(t) > 15*time.Second) {
		x.State, x.Stage, x.Problem = turnFailed, "", tr(x.Locale, "problem.late")
	}
}

// expire closes a proposal whose time is over.
func (a *Action) expire() {
	if a.State == actProposed && past(a.Expires) {
		a.State = actExpired
	}
}

func (t *Talk) settle() {
	for _, x := range t.Turns {
		x.overdue()
		for _, a := range x.Actions {
			a.expire()
		}
	}
}

func (t *Talk) pending() bool {
	return len(t.Turns) > 0 && t.Turns[len(t.Turns)-1].State == turnPending
}

// open reports work for the engine.
func (t *Talk) open() bool {
	return slices.ContainsFunc(t.Turns, func(x *Turn) bool {
		return x.State == turnPending || slices.ContainsFunc(x.Actions, func(a *Action) bool { return a.State == actConfirmed || a.State == actRunning })
	})
}

// Store is KOMBINAT_DATA: talks/KEY.json, a lock, and the two files with which runs and engine notice each other.
type Store struct{ dir string }

var (
	talkRe = regexp.MustCompile(`^[a-z0-9:_-]{1,80}$`)
	idRe   = regexp.MustCompile(`^[ta][0-9a-f]{24}$`)
)

func openStore() (Store, error) {
	dir := os.Getenv("KOMBINAT_DATA")
	if dir == "" {
		return Store{}, fail("config", "KOMBINAT_DATA must name the module's data directory: run through kombinat")
	}
	return Store{dir}, os.MkdirAll(filepath.Join(dir, "talks"), 0o700)
}

func (s Store) path(parts ...string) string {
	return filepath.Join(append([]string{s.dir}, parts...)...)
}

// key names a conversation's file; every id of a turn or an action starts with it.
func key(name string) string {
	sum := sha256.Sum256([]byte(name))
	return hex.EncodeToString(sum[:6])
}

func newID(kind, name string) string {
	b := make([]byte, 6)
	_, _ = rand.Read(b)
	return kind + key(name) + hex.EncodeToString(b)
}

func keyOf(id string) (string, error) {
	if !idRe.MatchString(id) {
		return "", fail("invalid", "that is not the id of a turn or an action")
	}
	return id[1:13], nil
}

func (s Store) lock(name string, wait bool) (func(), error) {
	f, err := os.OpenFile(s.path(name), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	how := syscall.LOCK_EX
	if !wait {
		how |= syscall.LOCK_NB
	}
	for {
		if err = syscall.Flock(int(f.Fd()), how); !errors.Is(err, syscall.EINTR) {
			break
		}
	}
	if err != nil {
		f.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, nil
		}
		return nil, err
	}
	return func() { f.Close() }, nil
}

func (s Store) load(k string) (*Talk, error) {
	raw, err := os.ReadFile(s.path("talks", k+".json"))
	if errors.Is(err, os.ErrNotExist) {
		return nil, fail("not_found", "there is no such conversation")
	}
	if err != nil {
		return nil, err
	}
	var t Talk
	if err := json.Unmarshal(raw, &t); err != nil {
		return nil, fmt.Errorf("a conversation cannot be read: %v", err)
	}
	return &t, nil
}

func (s Store) save(t *Talk) error {
	raw, err := json.Marshal(t)
	if err != nil {
		return err
	}
	name := s.path("talks", key(t.Name)+".json")
	f, err := os.OpenFile(name+".new", os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	_, err = f.Write(raw)
	if err == nil {
		err = f.Sync() // a confirmed action must not be carried out twice after a crash
	}
	if err = errors.Join(err, f.Close()); err != nil {
		return err
	}
	return os.Rename(name+".new", name)
}

// update changes one kept conversation under the lock.
func (s Store) update(k string, fn func(t *Talk) error) error {
	unlock, err := s.lock("lock", true)
	if err != nil {
		return err
	}
	defer unlock()
	t, err := s.load(k)
	if err != nil {
		return err
	}
	if err := fn(t); err != nil {
		return err
	}
	return s.save(t)
}

// all reads every conversation, the latest first; one that cannot be read costs only itself.
func (s Store) all() ([]*Talk, error) {
	list, err := os.ReadDir(s.path("talks"))
	if err != nil {
		return nil, err
	}
	var out []*Talk
	for _, e := range list {
		if k, ok := strings.CutSuffix(e.Name(), ".json"); ok {
			if t, err := s.load(k); err == nil {
				out = append(out, t)
			}
		}
	}
	slices.SortStableFunc(out, func(a, b *Talk) int { return strings.Compare(b.Updated, a.Updated) })
	return out, nil
}

// prune deletes old conversations; the caller holds the lock. One the engine works on stays.
func (s Store) prune(c Config) error {
	all, err := s.all()
	if err != nil {
		return err
	}
	edge := stamp(time.Now().AddDate(0, 0, -c.Keep.Days))
	for i, t := range all {
		if t.settle(); (i >= c.Keep.Conversations || t.Updated < edge) && !t.open() {
			_ = os.Remove(s.path("talks", key(t.Name)+".json"))
		}
	}
	return nil
}

func (s Store) touch(name string) { _ = os.WriteFile(s.path(name), []byte(now()+"\n"), 0o600) }

// wake tells the engine that there is work.
func (s Store) wake() { s.touch("wake") }

func (s Store) beat() { s.touch("alive") }

func (s Store) alive() bool {
	st, err := os.Stat(s.path("alive"))
	return err == nil && time.Since(st.ModTime()) < 10*time.Second
}

func removeFile(name string) error {
	if err := os.Remove(name); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

func jsonInto(raw json.RawMessage, v any) error { return json.Unmarshal(raw, v) }
