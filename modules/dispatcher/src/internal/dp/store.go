package dp

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"syscall"
	"time"
)

// Dispatch states. waiting: no agent could take it yet, it is tried again at
// next_try; sent: a worker job runs it; done, failed and cancelled are final.
const (
	StWaiting   = "waiting"
	StSent      = "sent"
	StDone      = "done"
	StFailed    = "failed"
	StCancelled = "cancelled"
)

var States = []string{StWaiting, StSent, StDone, StFailed, StCancelled}

// Open reports whether a dispatch still waits for something.
func Open(s string) bool { return s == StWaiting || s == StSent }

// Step is one line of a dispatch's history.
type Step struct {
	At     string `json:"at"`
	Actor  string `json:"actor"`
	Action string `json:"action"`
	Note   string `json:"note,omitempty"`
}

// Attempt is one agent the work went to.
type Attempt struct {
	Agent    string             `json:"agent"`
	Entry    string             `json:"entry"`
	Pool     string             `json:"pool"`
	Params   map[string]string  `json:"params,omitempty"`
	Score    float64            `json:"score"`
	Parts    map[string]float64 `json:"parts,omitempty"`
	Reason   string             `json:"reason"`
	Job      int64              `json:"job,omitempty"`
	JobState string             `json:"job_state"`
	Tier     string             `json:"job_tier,omitempty"`
	Error    string             `json:"error,omitempty"`
	At       string             `json:"at"`
}

// Dispatch is one piece of work handed to the dispatcher.
type Dispatch struct {
	ID          int64             `json:"id"`
	Title       string            `json:"title"`
	Status      string            `json:"status"`
	Need        Need              `json:"need"`
	Forced      string            `json:"forced,omitempty"`
	Params      map[string]string `json:"params,omitempty"`
	Priority    string            `json:"priority,omitempty"`
	Task        string            `json:"task,omitempty"`
	Dir         string            `json:"dir,omitempty"`
	PromptBytes int               `json:"prompt_bytes"`
	Attempts    []Attempt         `json:"attempts"`
	Postpones   int               `json:"postpones"`
	NextTry     string            `json:"next_try,omitempty"`
	Reason      string            `json:"reason,omitempty"`
	RequestedBy string            `json:"requested_by"`
	Created     string            `json:"created_at"`
	Updated     string            `json:"updated_at"`
	Finished    string            `json:"finished_at,omitempty"`
	History     []Step            `json:"history"`
}

func (d *Dispatch) step(now time.Time, actor, action, note string) {
	d.Updated = stamp(now)
	d.History = append(d.History, Step{At: stamp(now), Actor: actor, Action: action, Note: note})
	if n := len(d.History) - 50; n > 0 {
		d.History = append([]Step(nil), d.History[n:]...)
	}
}

// last is the current attempt, or nil before the first.
func (d *Dispatch) last() *Attempt {
	if len(d.Attempts) == 0 {
		return nil
	}
	return &d.Attempts[len(d.Attempts)-1]
}

type storeDoc struct {
	NextID     int64       `json:"next_id"`
	Dispatches []*Dispatch `json:"dispatches"`
}

func (d *storeDoc) find(id int64) *Dispatch {
	for _, x := range d.Dispatches {
		if x.ID == id {
			return x
		}
	}
	return nil
}

// trim drops the oldest final dispatches past the limit.
func (d *storeDoc) trim(keep int) {
	if n := len(d.Dispatches) - keep; n > 0 {
		kept := d.Dispatches[:0]
		for _, x := range d.Dispatches {
			if n > 0 && !Open(x.Status) {
				n--
				continue
			}
			kept = append(kept, x)
		}
		d.Dispatches = kept
	}
}

// Store is the module's state in one data directory: dispatcher.json, and one
// work order per open dispatch under orders/ (kept for a retry, removed once final).
type Store struct{ Dir string }

const storeFile, lockFile = "dispatcher.json", "dispatcher.lock"

func (s Store) path(name string) string { return filepath.Join(s.Dir, name) }

func (s Store) orderPath(id int64) string {
	return filepath.Join(s.Dir, "orders", strconv.FormatInt(id, 10)+".txt")
}

// SaveOrder keeps a dispatch's work order for its attempts.
func (s Store) SaveOrder(id int64, prompt string) error {
	if err := os.MkdirAll(filepath.Join(s.Dir, "orders"), 0o700); err != nil {
		return err
	}
	return os.WriteFile(s.orderPath(id), []byte(prompt), 0o600)
}

// Order reads a dispatch's work order.
func (s Store) Order(id int64) (string, error) {
	b, err := os.ReadFile(s.orderPath(id))
	return string(b), err
}

// DropOrder removes a final dispatch's work order.
func (s Store) DropOrder(id int64) { _ = os.Remove(s.orderPath(id)) }

// Update runs fn on the state under an exclusive flock shared by every process
// of the module; when fn reports a change, the state is written to a temporary
// file and renamed over the old one.
func (s Store) Update(fn func(d *storeDoc) (bool, error)) error {
	if s.Dir == "" {
		return fail(exitConfig, "KOMBINAT_DATA must name the module's data directory: run through kombinat")
	}
	if err := os.MkdirAll(s.Dir, 0o700); err != nil {
		return err
	}
	lf, err := os.OpenFile(s.path(lockFile), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return err
	}
	defer lf.Close()
	if err := syscall.Flock(int(lf.Fd()), syscall.LOCK_EX); err != nil {
		return fmt.Errorf("lock %s: %w", lockFile, err)
	}
	defer syscall.Flock(int(lf.Fd()), syscall.LOCK_UN)
	d := &storeDoc{NextID: 1}
	b, err := os.ReadFile(s.path(storeFile))
	switch {
	case errors.Is(err, os.ErrNotExist):
	case err != nil:
		return err
	default:
		if err := json.Unmarshal(b, d); err != nil {
			return fmt.Errorf("%s: %v", storeFile, err)
		}
	}
	changed, err := fn(d)
	if err != nil || !changed {
		return err
	}
	out, err := json.MarshalIndent(d, "", " ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(s.Dir, storeFile+".*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(append(out, '\n')); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), s.path(storeFile))
}

// View reads the state under the same lock and changes nothing.
func (s Store) View(fn func(d *storeDoc) error) error {
	return s.Update(func(d *storeDoc) (bool, error) { return false, fn(d) })
}

func stamp(t time.Time) string { return t.UTC().Format(time.RFC3339) }

func parseStamp(s string) (time.Time, bool) {
	t, err := time.Parse(time.RFC3339, s)
	return t, err == nil
}
