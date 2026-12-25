package ev

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"time"
)

// States of an evaluation: open waits for a judge or the human.
const (
	Open    = "open"
	Judging = "judging"
	Settled = "settled"
)

const (
	Pass    = "pass"
	Partial = "partial"
	Failed  = "failed"
)

var worth = map[string]float64{Pass: 1, Partial: 0.5, Failed: 0}

// Fact is one thing a sensor measured.
type Fact struct {
	Key   string `json:"key"`
	Level string `json:"level"` // ok, warn or bad
	Text  string `json:"text"`
}

type Commit struct {
	Hash    string `json:"hash"`
	Subject string `json:"subject"`
}

// JudgeRun is the judge's job at the worker while it lives.
type JudgeRun struct {
	Agent   string    `json:"agent"`
	Pool    string    `json:"pool"`
	Job     int64     `json:"job"`
	Ticket  string    `json:"ticket,omitempty"`
	Started time.Time `json:"started_at"`
}

// Past is a verdict that a later one replaced.
type Past struct {
	Verdict string    `json:"verdict"`
	By      string    `json:"by"`
	At      time.Time `json:"at"`
}

// Evaluation is one finished worker job. Its id is the job's.
type Evaluation struct {
	Job         int64     `json:"job"`
	Agent       string    `json:"agent"`
	Pool        string    `json:"pool"`
	Title       string    `json:"title"`
	RequestedBy string    `json:"requested_by"`
	Finished    string    `json:"finished_at"`
	At          time.Time `json:"at"`
	State       string    `json:"state"`
	Verdict     string    `json:"verdict,omitempty"`
	By          string    `json:"by,omitempty"` // sensors, judge or human
	SettledAt   time.Time `json:"settled_at,omitzero"`
	Fixes       []string  `json:"fixes"`
	Notes       string    `json:"notes,omitempty"`
	// Question says what the sensors left open, Waiting why nothing judges it now.
	Question string    `json:"question,omitempty"`
	Waiting  string    `json:"waiting,omitempty"`
	Facts    []Fact    `json:"facts"`
	Commits  []Commit  `json:"commits,omitempty"`
	Judge    *JudgeRun `json:"judge,omitempty"`
	Tried    []string  `json:"tried,omitempty"`
	// Refused is set when a judge's job was cancelled, as a rejected stamp does: no other judge is asked.
	Refused  bool   `json:"refused,omitempty"`
	Previous []Past `json:"previous,omitempty"`
	// Counts is false when the failure says nothing about the agent.
	Counts bool `json:"counts"`
	// Seq orders verdicts for the regulator: a changed verdict is fresh evidence.
	Seq int64 `json:"seq"`
}

// Proof is one verdict a change of the regulator rests on.
type Proof struct {
	Job     int64  `json:"job"`
	Verdict string `json:"verdict"`
	By      string `json:"by"`
}

// Change is one step of the regulator, or of the human undoing one.
type Change struct {
	ID       int64     `json:"id"`
	At       time.Time `json:"at"`
	Agent    string    `json:"agent"`
	From     *float64  `json:"from"`
	To       *float64  `json:"to"`
	Why      string    `json:"why"`
	Settled  int       `json:"settled"` // jobs the sensors settled
	Judged   int       `json:"judged"`  // of the others, those with a verdict
	Open     int       `json:"open"`    // and those without one
	Evidence []Proof   `json:"evidence"`
	Undoes   int64     `json:"undoes,omitempty"`
	Undone   bool      `json:"undone,omitempty"`
}

// Quality is the regulator's value of one agent.
type Quality struct {
	Value *float64  `json:"value"`
	At    time.Time `json:"at"`
	Seq   int64     `json:"seq"` // the newest verdict the value rests on
	// Evidence before an undo no longer counts.
	SinceSeq int64     `json:"since_seq"`
	Since    time.Time `json:"since,omitzero"`
}

type doc struct {
	Cursor      int64               `json:"cursor"` // the last worker event read
	Based       bool                `json:"based"`
	LastTick    time.Time           `json:"last_tick,omitzero"`
	Problem     string              `json:"problem,omitempty"`
	JudgeRuns   []time.Time         `json:"judge_runs"` // starts of the last 24 hours, for judge.per_day
	JudgeJobs   []int64             `json:"judge_jobs"`
	NextSeq     int64               `json:"next_seq"`
	NextChange  int64               `json:"next_change"`
	Evaluations []*Evaluation       `json:"evaluations"`
	Quality     map[string]*Quality `json:"quality"`
	Changes     []*Change           `json:"changes"`
}

func (d *doc) find(job int64) *Evaluation {
	for _, e := range d.Evaluations {
		if e.Job == job {
			return e
		}
	}
	return nil
}

// put adds an evaluation, or replaces the one of the same job.
func (d *doc) put(e *Evaluation, keep int) {
	for i, old := range d.Evaluations {
		if old.Job == e.Job {
			d.Evaluations[i] = e
			return
		}
	}
	d.Evaluations = append(d.Evaluations, e)
	for i := 0; len(d.Evaluations) > keep && i < len(d.Evaluations); {
		if d.Evaluations[i].State == Judging {
			i++
			continue
		}
		d.Evaluations = append(d.Evaluations[:i], d.Evaluations[i+1:]...)
	}
}

// settle gives a verdict; an earlier one stays in Previous.
func (d *doc) settle(e *Evaluation, verdict, by string, fixes []string, notes string, at time.Time) {
	if e.Verdict != "" {
		e.Previous = append(e.Previous, Past{e.Verdict, e.By, e.SettledAt})
		if len(e.Previous) > 10 {
			e.Previous = e.Previous[len(e.Previous)-10:]
		}
	}
	d.NextSeq++
	e.State, e.Verdict, e.By, e.SettledAt, e.Seq = Settled, verdict, by, at, d.NextSeq
	e.Fixes, e.Notes, e.Waiting = append([]string{}, fixes...), notes, ""
}

type store struct{ dir string }

func openStore() (store, error) {
	dir := os.Getenv("KOMBINAT_DATA")
	if dir == "" {
		return store{}, fail("config", "KOMBINAT_DATA must name the module's data directory: run through kombinat")
	}
	return store{dir}, nil
}

// lock takes an exclusive lock; with wait false it reports conflict at once.
func (s store) lock(name string, wait bool) (func(), error) {
	f, err := os.OpenFile(filepath.Join(s.dir, name), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	how := syscall.LOCK_EX
	if !wait {
		how |= syscall.LOCK_NB
	}
	if err := syscall.Flock(int(f.Fd()), how); err != nil {
		f.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, fail("conflict", "another tick is running")
		}
		return nil, err
	}
	return func() { f.Close() }, nil
}

func (s store) read() (*doc, error) {
	d := &doc{Quality: map[string]*Quality{}}
	raw, err := os.ReadFile(filepath.Join(s.dir, "evaluations.json"))
	if errors.Is(err, os.ErrNotExist) {
		return d, nil
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(raw, d); err != nil {
		return nil, fail("internal", "evaluations.json is damaged: %v", err)
	}
	if d.Quality == nil {
		d.Quality = map[string]*Quality{}
	}
	return d, nil
}

// update changes the state under a lock and replaces the file by a rename.
func (s store) update(fn func(*doc) error) error {
	unlock, err := s.lock("evaluations.lock", true)
	if err != nil {
		return err
	}
	defer unlock()
	d, err := s.read()
	if err != nil {
		return err
	}
	if err := fn(d); err != nil {
		return err
	}
	raw, err := json.Marshal(d)
	if err != nil {
		return err
	}
	tmp := filepath.Join(s.dir, "evaluations.json.new")
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, filepath.Join(s.dir, "evaluations.json"))
}
