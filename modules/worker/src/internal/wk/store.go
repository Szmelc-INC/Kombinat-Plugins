package wk

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"syscall"
	"time"
)

// Job states. pending_approval, queued and running are active.
const (
	StatePending   = "pending_approval"
	StateQueued    = "queued"
	StateRunning   = "running"
	StateDone      = "done"
	StateFailed    = "failed"
	StateCancelled = "cancelled"
)

var States = []string{StatePending, StateQueued, StateRunning, StateDone, StateFailed, StateCancelled}

// Job is one prompt for one agent. The prompt and the answer live in files
// next to the store (jobs/ID.prompt, jobs/ID.out), never in the event log.
type Job struct {
	ID          int64  `json:"id"`
	Agent       string `json:"agent"`
	Adapter     string `json:"adapter"`
	Tier        string `json:"tier"`
	Task        int64  `json:"task,omitempty"`
	Title       string `json:"title"`
	Priority    int    `json:"priority"`
	State       string `json:"state"`
	RequestedBy string `json:"requested_by"`
	Approval    int64  `json:"approval,omitempty"`
	Digest      string `json:"digest,omitempty"`
	PromptBytes int    `json:"prompt_bytes"`
	Worker      string `json:"worker,omitempty"`
	Created     string `json:"created_at"`
	Started     string `json:"started_at,omitempty"`
	Finished    string `json:"finished_at,omitempty"`
	ExitCode    *int   `json:"exit_code,omitempty"`
	WallMS      int64  `json:"wall_ms,omitempty"`
	OutputBytes int    `json:"output_bytes,omitempty"`
	OutputSHA   string `json:"output_sha256,omitempty"`
	Truncated   bool   `json:"output_truncated,omitempty"`
	Error       string `json:"error,omitempty"`
	StderrTail  string `json:"stderr_tail,omitempty"`
	// CancelBy is set while a running job waits for its worker to stop it.
	CancelBy     string   `json:"cancel_requested_by,omitempty"`
	CancelReason string   `json:"cancel_reason,omitempty"`
	Notes        []string `json:"notes,omitempty"`

	// The snapshot of what runs, frozen when the job is queued, so an
	// approval stamps exactly that (DECISIONS.md 43). Jobs queued before it
	// have no Command and look their agent up in the worker's list.
	Command        []string `json:"command,omitempty"`
	TimeoutSeconds int      `json:"timeout_seconds,omitempty"`
	PassEnv        []string `json:"pass_env,omitempty"`
	Source         string   `json:"source,omitempty"`
	Dir            string   `json:"dir,omitempty"`
	Model          string   `json:"model,omitempty"`
	Effort         string   `json:"effort,omitempty"`
}

// snapshotPayload adds what the job froze to an event's payload.
func (j *Job) snapshotPayload(p map[string]any) map[string]any {
	for k, v := range map[string]string{"source": j.Source, "dir": j.Dir, "model": j.Model, "effort": j.Effort} {
		if v != "" {
			p[k] = v
		}
	}
	return p
}

// snapshot is the agent a job froze when it was queued.
func (j *Job) snapshot() Agent {
	return Agent{Name: j.Agent, Command: j.Command, Adapter: j.Adapter, Tier: j.Tier, TimeoutSeconds: j.TimeoutSeconds, PassEnv: j.PassEnv}
}

// Active reports whether the job still waits or runs.
func (j *Job) Active() bool {
	return j.State == StatePending || j.State == StateQueued || j.State == StateRunning
}

type storeDoc struct {
	NextID int64  `json:"next_id"`
	Jobs   []*Job `json:"jobs"`
}

func (d *storeDoc) find(id int64) *Job {
	for _, j := range d.Jobs {
		if j.ID == id {
			return j
		}
	}
	return nil
}

// Store is the job queue in one data directory.
type Store struct{ Dir string }

const storeFile, lockFile = "jobs.json", "jobs.lock"

func (s Store) path(parts ...string) string {
	return filepath.Join(append([]string{s.Dir}, parts...)...)
}

// Update runs fn on the queue under an exclusive flock shared by every
// process of the module; when fn reports a change, the queue is written to a
// temporary file and renamed over the old one.
func (s Store) Update(fn func(d *storeDoc) (bool, error)) error {
	if err := os.MkdirAll(s.path("jobs"), 0o700); err != nil {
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
	tmp := s.path(storeFile + ".tmp")
	if err := os.WriteFile(tmp, append(out, '\n'), 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, s.path(storeFile))
}

// Read returns a snapshot of the queue.
func (s Store) Read() (*storeDoc, error) {
	var snap *storeDoc
	err := s.Update(func(d *storeDoc) (bool, error) { snap = d; return false, nil })
	return snap, err
}

func (s Store) promptFile(id int64) string {
	return s.path("jobs", strconv.FormatInt(id, 10)+".prompt")
}
func (s Store) outFile(id int64) string { return s.path("jobs", strconv.FormatInt(id, 10)+".out") }

// prune drops the oldest finished jobs past keep, with their files.
func (s Store) prune(d *storeDoc, keep int) {
	var done []*Job
	for _, j := range d.Jobs {
		if !j.Active() {
			done = append(done, j)
		}
	}
	if len(done) <= keep {
		return
	}
	sort.Slice(done, func(a, b int) bool { return done[a].ID < done[b].ID })
	drop := map[int64]bool{}
	for _, j := range done[:len(done)-keep] {
		drop[j.ID] = true
		os.Remove(s.promptFile(j.ID))
		os.Remove(s.outFile(j.ID))
	}
	kept := d.Jobs[:0]
	for _, j := range d.Jobs {
		if !drop[j.ID] {
			kept = append(kept, j)
		}
	}
	d.Jobs = kept
}

// ---- heartbeats --------------------------------------------------------------

func (s Store) beat(worker string) error {
	if err := os.MkdirAll(s.path("run"), 0o700); err != nil {
		return err
	}
	p := s.path("run", worker+".alive")
	now := time.Now()
	if err := os.Chtimes(p, now, now); err == nil {
		return nil
	}
	return os.WriteFile(p, nil, 0o600)
}

func (s Store) forget(worker string) { os.Remove(s.path("run", worker+".alive")) }

// alive lists workers whose heartbeat is younger than window.
func (s Store) alive(window time.Duration) map[string]time.Time {
	out := map[string]time.Time{}
	ents, _ := os.ReadDir(s.path("run"))
	for _, e := range ents {
		name, ok := cutSuffix(e.Name(), ".alive")
		if !ok {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		if time.Since(info.ModTime()) <= window {
			out[name] = info.ModTime()
		} else if time.Since(info.ModTime()) > 24*time.Hour {
			os.Remove(s.path("run", e.Name()))
		}
	}
	return out
}

func cutSuffix(s, suf string) (string, bool) {
	if len(s) > len(suf) && s[len(s)-len(suf):] == suf {
		return s[:len(s)-len(suf)], true
	}
	return s, false
}

// ---- redaction -----------------------------------------------------------------

var builtinRedact = []*regexp.Regexp{
	regexp.MustCompile(`-----BEGIN [A-Z ]*PRIVATE KEY-----[\s\S]*?-----END [A-Z ]*PRIVATE KEY-----`),
	regexp.MustCompile(`\b(?:sk|pk|rk)-[A-Za-z0-9_-]{16,}`),
	regexp.MustCompile(`\bgh[pousr]_[A-Za-z0-9]{20,}`),
	regexp.MustCompile(`\bgithub_pat_[A-Za-z0-9_]{20,}`),
	regexp.MustCompile(`\bxox[abposr]-[A-Za-z0-9-]{10,}`),
	regexp.MustCompile(`\bAKIA[0-9A-Z]{16}\b`),
	regexp.MustCompile(`\bAIza[0-9A-Za-z_-]{30,}`),
	regexp.MustCompile(`\beyJ[A-Za-z0-9_-]{10,}\.[A-Za-z0-9_-]{10,}\.[A-Za-z0-9_-]{10,}`),
}

// assignRe matches `key = value` and `key: value` where the key names a secret.
var assignRe = regexp.MustCompile(`(?i)\b((?:password|passwd|secret|token|api[_-]?key|access[_-]?key|private[_-]?key|auth|credential)s?\b[ \t]*[:=][ \t]*)("[^"\n]*"|'[^'\n]*'|[^\s"']+)`)

const redacted = "[redacted]"

// Redact removes secret shapes from text an agent or adapter produced.
func (c *Config) Scrub(s string) string {
	for _, re := range builtinRedact {
		s = re.ReplaceAllString(s, redacted)
	}
	s = assignRe.ReplaceAllString(s, "${1}"+redacted)
	for _, re := range c.redact {
		s = re.ReplaceAllString(s, redacted)
	}
	return s
}
