package pr

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
	"time"
)

// Proposal states. new waits for the human; taken and done belong to the
// dispatcher (queue R16) and no command of this module sets them.
const (
	StatusNew      = "new"
	StatusApproved = "approved"
	StatusRejected = "rejected"
	StatusTaken    = "taken"
	StatusDone     = "done"
)

var Statuses = []string{StatusNew, StatusApproved, StatusRejected, StatusTaken, StatusDone}

// Run states. collecting: the pack is being built; thinking: the job waits or
// runs at the worker; done and failed are final.
const (
	RunCollecting = "collecting"
	RunThinking   = "thinking"
	RunDone       = "done"
	RunFailed     = "failed"
)

// Fields is what a proposal says; the human's input and an agent's answer go
// through the same Clean.
type Fields struct {
	Title     string   `json:"title"`
	Summary   string   `json:"summary"`
	Why       string   `json:"why"`
	FirstStep string   `json:"first_step"`
	Category  string   `json:"category"`
	Horizon   string   `json:"horizon"`
	Effort    string   `json:"effort"`
	Impact    int      `json:"impact"`
	AgentHint string   `json:"agent_hint"`
	Tags      []string `json:"tags"`
	Sources   []string `json:"sources"`
	// Project is the directory the work belongs to: empty or an absolute,
	// clean path (DECISIONS.md 52).
	Project string `json:"project"`
}

// Comment is one note on a proposal, by anyone.
type Comment struct {
	Actor string `json:"actor"`
	At    string `json:"at"`
	Text  string `json:"text"`
}

// Proposal is one idea on the list.
type Proposal struct {
	ID int64 `json:"id"`
	Fields
	Status     string    `json:"status"`
	ProposedBy string    `json:"proposed_by"`
	Run        int64     `json:"run,omitempty"`
	Created    string    `json:"created_at"`
	Updated    string    `json:"updated_at"`
	DecidedBy  string    `json:"decided_by,omitempty"`
	DecidedAt  string    `json:"decided_at,omitempty"`
	Reason     string    `json:"reason,omitempty"`
	Original   *Fields   `json:"original,omitempty"`
	Comments   []Comment `json:"comments,omitempty"`
}

// Tombstone keeps what a purged proposal leaves behind: enough for the
// proposer never to repeat it and to learn from its rejection.
type Tombstone struct {
	ID         int64  `json:"id"`
	Title      string `json:"title"`
	Category   string `json:"category"`
	ProposedBy string `json:"proposed_by"`
	Reason     string `json:"reason"`
	PurgedAt   string `json:"purged_at"`
}

// Entry is one line of the history the proposer learns from.
type Entry struct {
	At       string         `json:"at"`
	Actor    string         `json:"actor"`
	Action   string         `json:"action"`
	Proposal int64          `json:"proposal,omitempty"`
	Run      int64          `json:"run,omitempty"`
	Data     map[string]any `json:"data,omitempty"`
}

// Source is one line of a run's manifest: what the pack read and how much.
type Source struct {
	Name  string `json:"name"`
	Bytes int    `json:"bytes"`
	Items int    `json:"items"`
	Note  string `json:"note,omitempty"`
}

// Skip is an item of an answer that was not kept, and why.
type Skip struct {
	Title  string `json:"title"`
	Reason string `json:"reason"`
}

// Run is one round of the proposer.
type Run struct {
	ID          int64    `json:"id"`
	Status      string   `json:"status"`
	RequestedBy string   `json:"requested_by"`
	Agent       string   `json:"agent"`
	Count       int      `json:"count"`
	Focus       string   `json:"focus,omitempty"`
	Lenses      []string `json:"lenses,omitempty"`
	Claim       string   `json:"claim,omitempty"`
	Job         int64    `json:"job,omitempty"`
	JobState    string   `json:"job_state,omitempty"`
	PackBytes   int      `json:"pack_bytes,omitempty"`
	PackSHA     string   `json:"pack_sha256,omitempty"`
	Manifest    []Source `json:"manifest,omitempty"`
	Projects    []string `json:"projects,omitempty"`
	Created     string   `json:"created_at"`
	Finished    string   `json:"finished_at,omitempty"`
	Error       string   `json:"error,omitempty"`
	Kept        []int64  `json:"kept,omitempty"`
	Skipped     []Skip   `json:"skipped,omitempty"`
}

// Active reports whether the run still holds the single proposer slot.
func (r *Run) Active() bool { return r.Status == RunCollecting || r.Status == RunThinking }

type storeDoc struct {
	NextID     int64        `json:"next_id"`
	NextRun    int64        `json:"next_run"`
	Proposals  []*Proposal  `json:"proposals"`
	Tombstones []*Tombstone `json:"tombstones"`
	Runs       []*Run       `json:"runs"`
	History    []*Entry     `json:"history"`
}

func (d *storeDoc) find(id int64) *Proposal {
	for _, p := range d.Proposals {
		if p.ID == id {
			return p
		}
	}
	return nil
}

func (d *storeDoc) run(id int64) *Run {
	for _, r := range d.Runs {
		if r.ID == id {
			return r
		}
	}
	return nil
}

func (d *storeDoc) activeRun() *Run {
	for _, r := range d.Runs {
		if r.Active() {
			return r
		}
	}
	return nil
}

func (d *storeDoc) record(actor, action string, proposal, run int64, data map[string]any) {
	d.History = append(d.History, &Entry{At: now(), Actor: actor, Action: action, Proposal: proposal, Run: run, Data: data})
}

// trim drops the oldest finished runs and history lines past the limits.
func (d *storeDoc) trim(runs, history int) {
	if n := len(d.Runs) - runs; n > 0 {
		kept := d.Runs[:0]
		for _, r := range d.Runs {
			if n > 0 && !r.Active() {
				n--
				continue
			}
			kept = append(kept, r)
		}
		d.Runs = kept
	}
	if n := len(d.History) - history; n > 0 {
		d.History = append([]*Entry(nil), d.History[n:]...)
	}
}

// Store is the module's state in one data directory.
type Store struct{ Dir string }

const storeFile, lockFile = "proposals.json", "proposals.lock"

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
	d := &storeDoc{NextID: 1, NextRun: 1}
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

func now() string { return time.Now().UTC().Format(time.RFC3339) }
