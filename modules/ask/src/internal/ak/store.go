package ak

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"syscall"
)

// States of an answer. sending is this module's own, the others are the
// worker's; the last three are final.
const (
	stateSending   = "sending"
	statePending   = "pending_approval"
	stateQueued    = "queued"
	stateRunning   = "running"
	stateDone      = "done"
	stateFailed    = "failed"
	stateCancelled = "cancelled"
)

// Answer is one agent's side of a question. Its text is a file of its own.
type Answer struct {
	Agent    string `json:"agent"`
	Model    string `json:"model,omitempty"`
	Place    string `json:"place"`
	State    string `json:"state"`
	Job      int64  `json:"job,omitempty"`
	Approval int64  `json:"approval,omitempty"`
	Error    string `json:"error,omitempty"`
	// Limit: a usage limit of the agent's service stopped it; LimitUntil is when it resets, when that is known.
	Limit      bool   `json:"limit,omitempty"`
	LimitUntil string `json:"limit_until,omitempty"`
	Started    string `json:"started_at,omitempty"`
	Finished   string `json:"finished_at,omitempty"`
	WallMS     int64  `json:"wall_ms,omitempty"`
	Bytes      int    `json:"bytes,omitempty"`
	// Truncated: the agent said more than the worker or this module keeps.
	Truncated bool `json:"truncated,omitempty"`

	// Filled for the reader, never stored.
	Wait string `json:"wait,omitempty"`
	Text string `json:"text,omitempty"`
	Cut  bool   `json:"cut,omitempty"`
}

func (a *Answer) open() bool {
	return a.State != stateDone && a.State != stateFailed && a.State != stateCancelled
}

// Question is one prompt and who was asked.
type Question struct {
	ID       int64     `json:"id"`
	Title    string    `json:"title"`
	Prompt   string    `json:"prompt,omitempty"`
	AskedBy  string    `json:"asked_by"`
	Created  string    `json:"created_at"`
	Finished string    `json:"finished_at,omitempty"`
	Answers  []*Answer `json:"answers"`

	// Filled for the reader, never stored.
	State string `json:"state,omitempty"`
	Note  string `json:"note,omitempty"`
}

// The state of a whole question.
const (
	allAnswered  = "answered"
	someFailed   = "failed"
	stillWaiting = "waiting"
)

// status is waiting while anybody still may answer, then failed or answered.
func (q *Question) status() string {
	s := allAnswered
	for _, a := range q.Answers {
		if a.open() {
			return stillWaiting
		}
		if a.State != stateDone {
			s = someFailed
		}
	}
	return s
}

// store keeps questions/ID.json and questions/ID-N.txt, N being the place of
// the answer in the question.
type store struct{ dir string }

func newStore() (store, error) {
	d := os.Getenv("KOMBINAT_DATA")
	if d == "" {
		return store{}, fail("config", "KOMBINAT_DATA must name the module's data directory: run through kombinat")
	}
	d = filepath.Join(d, "questions")
	return store{d}, os.MkdirAll(d, 0o700)
}

func (s store) file(id int64) string { return filepath.Join(s.dir, fmt.Sprintf("%d.json", id)) }

func (s store) textFile(id int64, n int) string {
	return filepath.Join(s.dir, fmt.Sprintf("%d-%d.txt", id, n))
}

func (s store) locked(fn func() error) error {
	f, err := os.OpenFile(filepath.Join(s.dir, ".lock"), os.O_CREATE|os.O_RDWR, 0o600)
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

func (s store) write(name string, data []byte) error {
	f, err := os.CreateTemp(s.dir, ".new-*") // mode 0600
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

func (s store) save(q *Question) error {
	raw, err := json.MarshalIndent(q, "", " ")
	if err != nil {
		return err
	}
	return s.write(s.file(q.ID), append(raw, '\n'))
}

func (s store) load(id int64) (*Question, error) {
	raw, err := os.ReadFile(s.file(id))
	if errors.Is(err, os.ErrNotExist) {
		return nil, fail("not_found", "no question %d", id)
	}
	if err != nil {
		return nil, err
	}
	var q Question
	if err := json.Unmarshal(raw, &q); err != nil {
		return nil, fmt.Errorf("question %d cannot be read: %v", id, err)
	}
	return &q, nil
}

// ids are the kept questions, newest first.
func (s store) ids() ([]int64, error) {
	entries, err := os.ReadDir(s.dir)
	if err != nil {
		return nil, err
	}
	var ids []int64
	for _, e := range entries {
		if base, ok := strings.CutSuffix(e.Name(), ".json"); ok {
			if n, err := strconv.ParseInt(base, 10, 64); err == nil {
				ids = append(ids, n)
			}
		}
	}
	sort.Slice(ids, func(a, b int) bool { return ids[a] > ids[b] })
	return ids, nil
}

// add gives q the next number, saves it and forgets the oldest finished
// questions beyond keep. Numbers are never used twice.
func (s store) add(q *Question, keep int) error {
	return s.locked(func() error {
		ids, err := s.ids()
		if err != nil {
			return err
		}
		counter := filepath.Join(s.dir, ".last")
		raw, _ := os.ReadFile(counter)
		last, _ := strconv.ParseInt(strings.TrimSpace(string(raw)), 10, 64)
		if len(ids) > 0 {
			last = max(last, ids[0])
		}
		q.ID = last + 1
		if err := s.write(counter, []byte(strconv.FormatInt(q.ID, 10)+"\n")); err != nil {
			return err
		}
		if err := s.save(q); err != nil {
			return err
		}
		for _, id := range ids[min(len(ids), keep-1):] {
			old, err := s.load(id)
			if err != nil || old.status() == stillWaiting {
				continue
			}
			for n := range old.Answers {
				_ = os.Remove(s.textFile(id, n))
			}
			_ = os.Remove(s.file(id))
		}
		return nil
	})
}

// update changes one stored question under the lock and returns it.
func (s store) update(id int64, fn func(q *Question) error) (q *Question, err error) {
	err = s.locked(func() error {
		if q, err = s.load(id); err != nil {
			return err
		}
		if err := fn(q); err != nil {
			return err
		}
		return s.save(q)
	})
	if err != nil {
		return nil, err
	}
	return q, nil
}
