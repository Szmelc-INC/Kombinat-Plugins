package sc

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
	"time"
)

// Slot states. planned waits for its time; held waits for the human; sending
// lasts while one process hands the work to the worker; sent waits for the
// job; done, failed and cancelled are final.
const (
	StPlanned   = "planned"
	StHeld      = "held"
	StSending   = "sending"
	StSent      = "sent"
	StDone      = "done"
	StFailed    = "failed"
	StCancelled = "cancelled"
)

var States = []string{StPlanned, StHeld, StSending, StSent, StDone, StFailed, StCancelled}

// Open reports whether a slot still waits for something.
func Open(s string) bool { return s == StPlanned || s == StHeld || s == StSending || s == StSent }

// Step is one line of a slot's history.
type Step struct {
	At     string `json:"at"`
	Actor  string `json:"actor"`
	Action string `json:"action"`
	Note   string `json:"note,omitempty"`
}

// Slot is one approved proposal on the schedule.
type Slot struct {
	ID        int64  `json:"id"`
	Proposal  int64  `json:"proposal"`
	Approved  string `json:"approved_at"`
	Title     string `json:"title"`
	Category  string `json:"category"`
	Effort    string `json:"effort"`
	Impact    int    `json:"impact"`
	Hint      string `json:"agent_hint"`
	Dir       string `json:"dir,omitempty"`
	Status    string `json:"status"`
	At        string `json:"scheduled_at"`
	Pinned    bool   `json:"pinned"`
	Agent     string `json:"agent,omitempty"`
	Note      string `json:"note,omitempty"`
	Reason    string `json:"reason,omitempty"`
	Claim     string `json:"claim,omitempty"`
	Job       int64  `json:"job,omitempty"`
	JobState  string `json:"job_state,omitempty"`
	SentAgent string `json:"sent_agent,omitempty"`
	SentAt    string `json:"sent_at,omitempty"`
	SentBy    string `json:"sent_by,omitempty"`
	Finished  string `json:"finished_at,omitempty"`
	Created   string `json:"created_at"`
	Updated   string `json:"updated_at"`
	History   []Step `json:"history"`
}

func (s *Slot) step(now time.Time, actor, action, note string) {
	s.Updated = stamp(now)
	s.History = append(s.History, Step{At: stamp(now), Actor: actor, Action: action, Note: note})
	if n := len(s.History) - 50; n > 0 {
		s.History = append([]Step(nil), s.History[n:]...)
	}
}

type storeDoc struct {
	NextID int64   `json:"next_id"`
	Slots  []*Slot `json:"slots"`
	// Seen holds "PROPOSAL@APPROVED_AT" for every approval ever planned, so a
	// slot the human cancelled is not planned again until the proposal is
	// approved anew.
	Seen []string `json:"seen"`
}

func (d *storeDoc) find(id int64) *Slot {
	for _, s := range d.Slots {
		if s.ID == id {
			return s
		}
	}
	return nil
}

func seenKey(proposal int64, approved string) string { return fmt.Sprintf("%d@%s", proposal, approved) }

// trim drops the oldest final slots past the limit and the oldest seen keys
// past a hundred times that.
func (d *storeDoc) trim(slots int) {
	if n := len(d.Slots) - slots; n > 0 {
		kept := d.Slots[:0]
		for _, s := range d.Slots {
			if n > 0 && !Open(s.Status) {
				n--
				continue
			}
			kept = append(kept, s)
		}
		d.Slots = kept
	}
	if n := len(d.Seen) - slots*100; n > 0 {
		d.Seen = append([]string(nil), d.Seen[n:]...)
	}
}

// Store is the module's state in one data directory.
type Store struct{ Dir string }

const storeFile, lockFile = "schedule.json", "schedule.lock"

func (s Store) path(name string) string { return filepath.Join(s.Dir, name) }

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
