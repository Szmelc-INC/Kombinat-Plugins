package rv

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// States of an item. open waits for the human now, later waits again when its
// time comes, fix waits for an agent; the other three are final.
const (
	stateOpen      = "open"
	stateLater     = "later"
	stateAccepted  = "accepted"
	stateFix       = "fix"
	stateAnswered  = "answered"
	stateWithdrawn = "withdrawn"
)

var states = []string{stateOpen, stateLater, stateAccepted, stateFix, stateAnswered, stateWithdrawn}

// Mark is one place on a picture. X, Y, W and H are fractions of the picture
// itself; W and H are 0 for a point.
type Mark struct {
	N       int      `json:"n"`
	Picture string   `json:"picture"`
	X       float64  `json:"x"`
	Y       float64  `json:"y"`
	W       float64  `json:"w"`
	H       float64  `json:"h"`
	Text    string   `json:"text"`
	Refs    []string `json:"refs"`
	// Done is the human's tick beside a remark of an earlier round.
	Done bool `json:"done,omitempty"`
}

// Round is what the human asked for before the item came back.
type Round struct {
	Round    int               `json:"round"`
	At       string            `json:"at"`
	Note     string            `json:"note"`
	NoteDone bool              `json:"note_done,omitempty"`
	Marks    []Mark            `json:"marks"`
	Before   *Picture          `json:"before,omitempty"`
	After    *Picture          `json:"after,omitempty"`
	Marked   map[string]string `json:"marked,omitempty"`
}

// Option is one answer an agent offers to its question.
type Option struct {
	Label string `json:"label"`
	About string `json:"about"`
}

// Decision is what undo brings back.
type Decision struct {
	State      string `json:"state"`
	Note       string `json:"note,omitempty"`
	Answer     string `json:"answer,omitempty"`
	DecidedAt  string `json:"decided_at,omitempty"`
	LaterUntil string `json:"later_until,omitempty"`
}

// Item is one thing for the human to look at.
type Item struct {
	ID        int64    `json:"id"`
	Project   string   `json:"project"`
	Kind      string   `json:"kind"`
	Title     string   `json:"title"`
	How       string   `json:"how"`
	Checked   []string `json:"checked"`
	Unseen    []string `json:"unseen"`
	Changed   []string `json:"changed"`
	Before    *Picture `json:"before"`
	After     *Picture `json:"after"`
	Next      string   `json:"next"`
	Options   []Option `json:"options"`
	Job       int64    `json:"job,omitempty"`
	By        string   `json:"by"`
	CreatedAt string   `json:"created_at"`
	Decision
	Round int `json:"round"`
	// Marks and Draft are kept while the human still writes; a decision sends them.
	Marks []Mark `json:"marks"`
	Draft string `json:"draft,omitempty"`
	// Marked: picture ("before", "after") to the copy with the numbers drawn on it.
	Marked map[string]string `json:"marked,omitempty"`
	// Sent is the worker's job that got the remarks.
	Sent int64     `json:"sent,omitempty"`
	Past []Round   `json:"past,omitempty"`
	Undo *Decision `json:"undo,omitempty"`
}

func (x *Item) waiting() bool { return x.State == stateOpen || x.State == stateLater }

// active items are never dropped to make room.
func (x *Item) active() bool { return x.waiting() || x.State == stateFix }

// decided says that a decision was made; what undo restores is kept beside it.
func (x *Item) decide(d Decision) {
	old := x.Decision
	x.Undo = &old
	d.DecidedAt = now()
	x.Decision = d
}

// store keeps items/ID.json and pictures/ID/FILE.
type store struct{ items, pictures string }

func newStore() (store, error) {
	if os.Getenv("KOMBINAT_DATA") == "" {
		return store{}, fail("config", "KOMBINAT_DATA must name the module's data directory: run through kombinat")
	}
	s := store{filepath.Join(dataDir(), "items"), filepath.Join(dataDir(), "pictures")}
	return s, errors.Join(os.MkdirAll(s.items, 0o700), os.MkdirAll(s.pictures, 0o700))
}

func (s store) file(id int64) string { return filepath.Join(s.items, fmt.Sprintf("%d.json", id)) }

// requestFile holds a correction too long for one prompt.
func (s store) requestFile(id int64) string {
	return filepath.Join(s.items, fmt.Sprintf("%d-request.txt", id))
}

func (s store) dir(id int64) string { return filepath.Join(s.pictures, strconv.FormatInt(id, 10)) }

func (s store) locked(fn func() error) error {
	f, err := os.OpenFile(filepath.Join(s.items, ".lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return err
	}
	defer f.Close()
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		return err
	}
	defer syscall.Flock(int(f.Fd()), syscall.LOCK_UN) //nolint:errcheck
	return fn()
}

// write replaces a file as a whole, readable for its owner only.
func write(name string, data []byte) error {
	f, err := os.CreateTemp(filepath.Dir(name), ".new-*") // mode 0600
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.Write(data)
	if err = errors.Join(err, f.Close()); err != nil {
		return err
	}
	return os.Rename(f.Name(), name)
}

func (s store) save(x *Item) error {
	raw, err := json.MarshalIndent(x, "", " ")
	if err != nil {
		return err
	}
	return write(s.file(x.ID), append(raw, '\n'))
}

// load reads one item; one put off opens by itself when its time has come.
func (s store) load(id int64) (*Item, error) {
	raw, err := os.ReadFile(s.file(id))
	if errors.Is(err, os.ErrNotExist) {
		return nil, fail("not_found", "no item %d", id)
	}
	if err != nil {
		return nil, err
	}
	var x Item
	if err := json.Unmarshal(raw, &x); err != nil {
		return nil, fmt.Errorf("item %d cannot be read: %v", id, err)
	}
	if t, err := time.Parse(time.RFC3339, x.LaterUntil); x.State == stateLater && (err != nil || !time.Now().Before(t)) {
		x.Decision, x.Undo = Decision{State: stateOpen}, nil
	}
	return &x, nil
}

// all items, newest first; a damaged file does not hide the rest.
func (s store) all() ([]*Item, error) {
	entries, err := os.ReadDir(s.items)
	if err != nil {
		return nil, err
	}
	out := []*Item{}
	for _, e := range entries {
		base, ok := strings.CutSuffix(e.Name(), ".json")
		id, err := strconv.ParseInt(base, 10, 64)
		if !ok || err != nil {
			continue
		}
		if x, err := s.load(id); err == nil {
			out = append(out, x)
		}
	}
	slices.SortFunc(out, func(a, b *Item) int { return int(b.ID - a.ID) })
	return out, nil
}

// next gives out a number; none is used twice.
func (s store) next(all []*Item) (int64, error) {
	counter := filepath.Join(s.items, ".last")
	raw, _ := os.ReadFile(counter)
	last, _ := strconv.ParseInt(strings.TrimSpace(string(raw)), 10, 64)
	if len(all) > 0 {
		last = max(last, all[0].ID)
	}
	return last + 1, write(counter, []byte(strconv.FormatInt(last+1, 10)+"\n"))
}

// update changes one item under the lock and returns it.
func (s store) update(id int64, fn func(x *Item) error) (x *Item, err error) {
	err = s.locked(func() error {
		if x, err = s.load(id); err != nil {
			return err
		}
		if err := fn(x); err != nil {
			return err
		}
		return s.save(x)
	})
	if err != nil {
		return nil, err
	}
	return x, nil
}

func (s store) drop(id int64) {
	_ = os.Remove(s.file(id))
	_ = os.Remove(s.requestFile(id))
	_ = os.RemoveAll(s.dir(id))
}

// used is how many bytes all pictures take.
func (s store) used() (n int64) {
	_ = filepath.WalkDir(s.pictures, func(_ string, d fs.DirEntry, err error) error {
		if err == nil && d.Type().IsRegular() {
			if info, err := d.Info(); err == nil {
				n += info.Size()
			}
		}
		return nil
	})
	return n
}

// room forgets the oldest decided items beyond history.keep and until extra
// bytes fit; what still waits for somebody is never dropped.
func (s store) room(all []*Item, c Config, extra int64) error {
	limit := int64(c.Pictures.TotalMB) << 20
	used := s.used() + extra
	var done []*Item
	for _, x := range all {
		if !x.active() {
			done = append(done, x)
		}
	}
	for i := len(done) - 1; i >= 0 && (i >= c.History.Keep || used > limit); i-- {
		s.drop(done[i].ID)
		used = s.used() + extra
	}
	if used > limit {
		return fail("conflict", "the pictures of waiting items take all %d MB (pictures.total_mb)", c.Pictures.TotalMB)
	}
	return nil
}

// orphanAge is how long an uploaded picture may wait for its mark.
const orphanAge = 24 * time.Hour

// sweep removes the files of an item that nothing names any more.
func (s store) sweep(x *Item) {
	keep := map[string]bool{}
	add := func(before, after *Picture, marks []Mark, drawn map[string]string) {
		for _, p := range []*Picture{before, after} {
			if p != nil {
				keep[p.File] = true
			}
		}
		for _, m := range marks {
			for _, r := range m.Refs {
				keep[r] = true
			}
		}
		for _, f := range drawn {
			keep[f] = true
		}
	}
	add(x.Before, x.After, x.Marks, x.Marked)
	for _, r := range x.Past {
		add(r.Before, r.After, r.Marks, r.Marked)
	}
	entries, _ := os.ReadDir(s.dir(x.ID))
	for _, e := range entries {
		info, err := e.Info()
		if err != nil || keep[e.Name()] {
			continue
		}
		young := time.Since(info.ModTime()) < orphanAge
		if young && (strings.HasPrefix(e.Name(), "ref-") || strings.HasPrefix(e.Name(), ".")) {
			continue
		}
		_ = os.Remove(filepath.Join(s.dir(x.ID), e.Name()))
	}
}

func now() string { return time.Now().UTC().Format(time.RFC3339) }
