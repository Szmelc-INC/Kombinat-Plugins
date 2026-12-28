package wk

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"sort"
	"strings"
	"time"
	"unicode/utf8"
)

// Worker is one module process: the CLI or the supervised loop.
type Worker struct {
	Cfg   Config
	Store Store
	Bus   *Bus
	Actor string
	// RawActor is KOMBINAT_ACTOR as given; "" is a run by hand (the human).
	RawActor string
	Name     string
	Logf     func(format string, a ...any)
}

func now() string { return time.Now().UTC().Format(time.RFC3339) }

func (w *Worker) emit(action string, j *Job, summary string, extra map[string]any) {
	p := map[string]any{"job": j.ID, "agent": j.Agent, "adapter": j.Adapter, "tier": j.Tier, "state": j.State, "requested_by": j.RequestedBy}
	if j.Task != 0 {
		p["task"] = j.Task
	}
	if j.Approval != 0 {
		p["approval"] = j.Approval
	}
	for k, v := range extra {
		p[k] = v
	}
	if err := w.Bus.Emit(action, fmt.Sprintf("job/%d", j.ID), summary, p); err != nil {
		w.Logf("event worker.%s for job %d: %v", action, j.ID, err)
	}
}

// syncTask moves a job's task; a failure only adds a note to the job.
func (w *Worker) syncTask(j *Job, status string) {
	if j.Task == 0 || !w.Cfg.Tasks.Sync {
		return
	}
	owner := ""
	if status == StateQueued {
		owner = j.Agent
	}
	if err := w.Bus.taskStatus(j.Task, status, owner); err != nil {
		note := fmt.Sprintf("task %d not moved to %s: %v", j.Task, status, err)
		w.Logf("job %d: %s", j.ID, note)
		_ = w.Store.Update(func(d *storeDoc) (bool, error) {
			if x := d.find(j.ID); x != nil && len(x.Notes) < 20 {
				x.Notes = append(x.Notes, note)
				return true, nil
			}
			return false, nil
		})
	}
}

// ---- enqueue -------------------------------------------------------------------

// EnqueueRequest is what the CLI collected.
type EnqueueRequest struct {
	Agent    string
	Prompt   string
	Task     int64
	Title    string
	Priority int
	Model    string
	Effort   string
	Dir      string
}

// gated reports whether a job waits for an approval: its tier is gated, or
// it runs in a directory of its own.
func (w *Worker) gated(j *Job) bool { return w.Cfg.Gated(j.Tier) || j.Dir != "" }

func cleanPrompt(p string, max int) (string, error) {
	p = strings.TrimSpace(p)
	switch {
	case p == "":
		return "", fail(exitUsage, "the prompt is empty")
	case !utf8.ValidString(p) || strings.ContainsRune(p, 0):
		return "", fail(exitUsage, "the prompt must be UTF-8 text without NUL bytes")
	case len(p) > max:
		return "", fail(exitUsage, "the prompt is %d bytes; queue.prompt_max_bytes is %d", len(p), max)
	}
	return p, nil
}

func cleanLine(s string, max int) string {
	s = strings.Join(strings.Fields(strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f || (r >= 0x202a && r <= 0x202e) || (r >= 0x2066 && r <= 0x2069) {
			return ' '
		}
		return r
	}, s)), " ")
	for len(s) > max {
		_, size := utf8.DecodeLastRuneInString(s)
		s = s[:len(s)-size]
	}
	return s
}

// TaskPrompt turns a task into the prompt an agent gets: body.prompt
// verbatim, else the title and body.summary in a fixed frame. Both are data
// written by humans or agents.
func TaskPrompt(t task) string {
	if p, ok := t.Body["prompt"].(string); ok && strings.TrimSpace(p) != "" {
		return p
	}
	var b strings.Builder
	b.WriteString("You are an agent in the Kombinat system. Do the task below and answer concisely, in the language of the task.\n\n# Task\n")
	b.WriteString(t.Title)
	b.WriteString("\n")
	if s, ok := t.Body["summary"].(string); ok && strings.TrimSpace(s) != "" {
		b.WriteString("\n# Description\n")
		b.WriteString(s)
		b.WriteString("\n")
	}
	return b.String()
}

func (w *Worker) Enqueue(r EnqueueRequest) (*Job, error) {
	a, note, err := w.LookupAgent(r.Agent)
	if err != nil {
		return nil, err
	}
	if note != "" {
		w.Logf("agent %s from the worker's own list: %s", a.Name, note)
	}
	if err := checkParams(a, r.Model, r.Effort); err != nil {
		return nil, err
	}
	dir := ""
	if r.Dir != "" {
		switch {
		case a.Access != "full":
			return nil, fail(exitUsage, "--dir: agent %s is not a full-access fleet agent; it runs in an empty directory", a.Name)
		case !w.Human():
			return nil, fail(exitConfig, "--dir: actor %s may not choose a directory (workdir.actors)", w.Actor)
		}
		if dir, err = w.CheckDir(r.Dir); err != nil {
			return nil, err
		}
	}
	if r.Priority < -100 || r.Priority > 100 {
		return nil, fail(exitUsage, "--priority must be -100..100")
	}
	title := cleanLine(r.Title, 200)
	if r.Task != 0 {
		if r.Prompt != "" {
			return nil, fail(exitUsage, "give a prompt or a task, not both")
		}
		t, err := w.Bus.taskShow(r.Task)
		if err != nil {
			var me *moduleError
			if errors.As(err, &me) && me.Code == "not_found" {
				return nil, fail(exitNotFound, "no task %d", r.Task)
			}
			return nil, err
		}
		r.Prompt = TaskPrompt(t)
		if title == "" {
			title = cleanLine(t.Title, 200)
		}
	}
	prompt, err := cleanPrompt(r.Prompt, w.Cfg.Queue.PromptMaxBytes)
	if err != nil {
		return nil, err
	}
	if title == "" {
		title = cleanLine(w.Cfg.Scrub(strings.SplitN(prompt, "\n", 2)[0]), 80)
	}
	j := &Job{Agent: a.Name, Adapter: a.Adapter, Tier: a.Tier, Task: r.Task, Title: title, Priority: r.Priority,
		State: StateQueued, RequestedBy: w.Actor, PromptBytes: len(prompt), Created: now(),
		Command: withParams(a.Command, r.Model, r.Effort), TimeoutSeconds: a.TimeoutSeconds, PassEnv: a.PassEnv,
		Source: a.Source, Dir: dir, Model: r.Model, Effort: r.Effort}
	gated := w.gated(j)
	if gated && !w.Bus.Has() {
		return nil, fail(exitConfig, "agent %s has tier %s, which waits for an approval: run through kombinat with the modules.call grant", r.Agent, a.Tier)
	}
	if gated {
		j.State = StatePending
	}
	err = w.Store.Update(func(d *storeDoc) (bool, error) {
		active := 0
		for _, x := range d.Jobs {
			if x.Active() {
				active++
				if r.Task != 0 && x.Task == r.Task {
					return false, fail(exitConflict, "task %d already has active job %d", r.Task, x.ID)
				}
			}
		}
		if active >= w.Cfg.Queue.MaxActive {
			return false, fail(exitConflict, "%d jobs are active; queue.max_active is %d", active, w.Cfg.Queue.MaxActive)
		}
		j.ID = d.NextID
		d.NextID++
		if err := os.WriteFile(w.Store.promptFile(j.ID), []byte(prompt), 0o600); err != nil {
			return false, err
		}
		d.Jobs = append(d.Jobs, j)
		return true, nil
	})
	if err != nil {
		return nil, err
	}
	if gated {
		cmd, _ := json.Marshal(j.Command)
		detail := fmt.Sprintf("worker job %d\nagent: %s (adapter %s, tier %s, from %s)\ncommand: %s\n", j.ID, j.Agent, j.Adapter, j.Tier, j.Source, cmd)
		if j.Dir != "" {
			detail += fmt.Sprintf("directory: %s (the agent works here with full access)\n", j.Dir)
		} else {
			detail += "directory: an empty one of its own\n"
		}
		if j.Task != 0 {
			detail += fmt.Sprintf("task: %d\n", j.Task)
		}
		detail += "\n--- prompt on stdin ---\n" + prompt
		ap, err := w.Bus.approvalRequest(a.Tier, cleanLine("Run agent "+j.Agent+": "+title, 200), detail, fmt.Sprintf("job/%d", j.ID), w.Cfg.Gate.Requester)
		if err != nil {
			// Nothing waits on a job without its approval: take it back out.
			_ = w.Store.Update(func(d *storeDoc) (bool, error) {
				kept := d.Jobs[:0]
				for _, x := range d.Jobs {
					if x.ID != j.ID {
						kept = append(kept, x)
					}
				}
				d.Jobs = kept
				os.Remove(w.Store.promptFile(j.ID))
				return true, nil
			})
			return nil, fmt.Errorf("asking approvals: %w", err)
		}
		j.Approval, j.Digest = ap.ID, ap.Digest
		if ap.State == "approved" {
			j.State = StateQueued
		}
		if err := w.Store.Update(func(d *storeDoc) (bool, error) {
			x := d.find(j.ID)
			if x == nil {
				return false, fail(exitNotFound, "job %d vanished", j.ID)
			}
			x.Approval, x.Digest = ap.ID, ap.Digest
			if x.State == StatePending && ap.State == "approved" {
				x.State = StateQueued
			}
			*j = *x
			return true, nil
		}); err != nil {
			return nil, err
		}
	}
	w.emit("enqueued", j, fmt.Sprintf("job %d for agent %s queued: %s", j.ID, j.Agent, j.Title), j.snapshotPayload(map[string]any{"prompt_bytes": j.PromptBytes, "priority": j.Priority}))
	w.syncTask(j, StateQueued)
	return j, nil
}

// ---- cancel ----------------------------------------------------------------------

// Cancel ends a waiting job at once and asks the owning worker to stop a
// running one. It reports whether the job is already cancelled.
func (w *Worker) Cancel(id int64, reason string) (*Job, bool, error) {
	reason = cleanLine(reason, 500)
	var j Job
	immediate := false
	err := w.Store.Update(func(d *storeDoc) (bool, error) {
		x := d.find(id)
		if x == nil {
			return false, fail(exitNotFound, "no job %d", id)
		}
		switch x.State {
		case StatePending, StateQueued:
			x.State, x.Finished, immediate = StateCancelled, now(), true
			x.Error = "cancelled by " + w.Actor
			if reason != "" {
				x.Error += ": " + reason
			}
		case StateRunning:
			if x.CancelBy == "" {
				x.CancelBy, x.CancelReason = w.Actor, reason
			}
		default:
			return false, fail(exitConflict, "job %d is %s already", id, x.State)
		}
		j = *x
		return true, nil
	})
	if err != nil {
		return nil, false, err
	}
	if immediate {
		if j.Approval != 0 {
			if err := w.Bus.approvalWithdraw(j.Approval, w.Cfg.Gate.Requester, "worker job cancelled"); err != nil {
				w.Logf("job %d: withdrawing approval %d: %v", j.ID, j.Approval, err)
			}
		}
		w.emit("cancelled", &j, fmt.Sprintf("job %d for agent %s cancelled before it ran", j.ID, j.Agent), map[string]any{"error": j.Error})
		w.syncTask(&j, "planned")
	}
	return &j, immediate, nil
}

// ---- limits and claims ------------------------------------------------------------

type counts struct {
	total               int
	agent, adapter, dir map[string]int
}

func countRunning(d *storeDoc) counts {
	c := counts{agent: map[string]int{}, adapter: map[string]int{}, dir: map[string]int{}}
	for _, j := range d.Jobs {
		if j.State == StateRunning {
			c.total++
			c.agent[j.Agent]++
			c.adapter[j.Adapter]++
			if j.Dir != "" {
				c.dir[j.Dir]++
			}
		}
	}
	return c
}

// waitReason says why a queued job cannot start now; "" means it can.
func (w *Worker) waitReason(j *Job, c counts) string {
	l := w.Cfg.Limits
	if c.total >= l.MaxParallel {
		return fmt.Sprintf("all %d slots are busy (limits.max_parallel)", l.MaxParallel)
	}
	if c.agent[j.Agent] >= l.PerAgent {
		return fmt.Sprintf("agent %s runs %d job(s) (limits.per_agent)", j.Agent, c.agent[j.Agent])
	}
	if n, ok := w.Cfg.AdapterLimit(j.Adapter); ok && c.adapter[j.Adapter] >= n {
		return fmt.Sprintf("adapter %s runs %d job(s) (limits.per_adapter)", j.Adapter, c.adapter[j.Adapter])
	}
	if j.Dir != "" && c.dir[j.Dir] > 0 {
		return fmt.Sprintf("another job runs in %s", j.Dir)
	}
	return ""
}

func queuedOrder(d *storeDoc) []*Job {
	var q []*Job
	for _, j := range d.Jobs {
		if j.State == StateQueued {
			q = append(q, j)
		}
	}
	sort.SliceStable(q, func(a, b int) bool {
		if q[a].Priority != q[b].Priority {
			return q[a].Priority > q[b].Priority
		}
		return q[a].ID < q[b].ID
	})
	return q
}

// claimed is a job this worker took, with what it needs to start it.
type claimed struct {
	job    Job
	agent  Agent
	prompt string
	// refused is set when the job cannot start; it is failed with this text.
	refused string
}

// claim takes the next queued job that fits the limits, counted over every
// worker under one lock, so two workers together never pass them.
func (w *Worker) claim() (*claimed, error) {
	var c *claimed
	err := w.Store.Update(func(d *storeDoc) (bool, error) {
		cnt := countRunning(d)
		for _, j := range queuedOrder(d) {
			if w.waitReason(j, cnt) != "" {
				continue
			}
			j.State, j.Worker, j.Started = StateRunning, w.Name, now()
			c = &claimed{job: *j}
			a, ok := j.snapshot(), true
			if len(j.Command) == 0 { // queued before snapshots: the worker's own list
				a, ok = w.Cfg.Agent(j.Agent)
			}
			dirErr := ""
			if j.Dir != "" {
				if got, err := w.CheckDir(j.Dir); err != nil {
					dirErr = err.Error()
				} else if got != j.Dir {
					dirErr = "it now resolves to " + got
				}
			}
			switch {
			case !ok:
				c.refused = fmt.Sprintf("agent %s is no longer configured", j.Agent)
			case a.Tier != j.Tier:
				c.refused = fmt.Sprintf("agent %s changed tier from %s to %s since the job was queued", j.Agent, j.Tier, a.Tier)
			case dirErr != "":
				c.refused = fmt.Sprintf("directory %s changed since the job was queued: %s", j.Dir, dirErr)
			case w.gated(j) && j.Approval == 0:
				c.refused = fmt.Sprintf("tier %s now waits for an approval, and this job has none", j.Tier)
			default:
				c.agent = a
				b, err := os.ReadFile(w.Store.promptFile(j.ID))
				if err != nil {
					c.refused = "the prompt file is gone: " + err.Error()
				}
				c.prompt = string(b)
			}
			return true, nil
		}
		return false, nil
	})
	return c, err
}

// result is what one adapter run produced.
type result struct {
	exit      *int
	wall      time.Duration
	output    string
	truncated bool
	stderr    string
	err       string
	cancelled string
}

// finish records a result; a job this worker no longer owns (failed as
// abandoned meanwhile) keeps its state, and the result is dropped.
func (w *Worker) finish(id int64, r result) {
	var j Job
	owned := false
	err := w.Store.Update(func(d *storeDoc) (bool, error) {
		x := d.find(id)
		if x == nil || x.State != StateRunning || x.Worker != w.Name {
			return false, nil
		}
		owned = true
		x.Finished, x.ExitCode, x.WallMS = now(), r.exit, r.wall.Milliseconds()
		x.StderrTail = w.Cfg.Scrub(r.stderr)
		switch {
		case r.cancelled != "":
			x.State, x.Error = StateCancelled, r.cancelled
		case r.err != "":
			x.State, x.Error = StateFailed, r.err
		default:
			x.State = StateDone
		}
		if r.output != "" {
			out := w.Cfg.Scrub(r.output)
			if err := os.WriteFile(w.Store.outFile(id), []byte(out), 0o600); err != nil {
				x.State, x.Error = StateFailed, "storing the answer: "+err.Error()
			} else {
				x.OutputBytes, x.OutputSHA, x.Truncated = len(out), sha(out), r.truncated
			}
		}
		x.CancelBy = ""
		w.Store.prune(d, w.Cfg.Queue.KeepFinished)
		j = *x
		return true, nil
	})
	if err != nil {
		w.Logf("job %d: recording the result: %v", id, err)
		return
	}
	if !owned {
		w.Logf("job %d: no longer ours (abandoned or gone); result dropped", id)
		return
	}
	extra := map[string]any{"worker": w.Name, "wall_ms": j.WallMS, "output_bytes": j.OutputBytes}
	if j.ExitCode != nil {
		extra["exit_code"] = *j.ExitCode
	}
	if j.OutputSHA != "" {
		extra["output_sha256"] = j.OutputSHA
		extra["output_truncated"] = j.Truncated
	}
	switch j.State {
	case StateDone:
		w.emit("done", &j, fmt.Sprintf("job %d: agent %s answered (%d bytes, %d ms)", j.ID, j.Agent, j.OutputBytes, j.WallMS), extra)
		w.syncTask(&j, StateDone)
	case StateCancelled:
		extra["error"] = j.Error
		w.emit("cancelled", &j, fmt.Sprintf("job %d: agent %s stopped: %s", j.ID, j.Agent, j.Error), extra)
		w.syncTask(&j, "planned")
	default:
		extra["error"] = j.Error
		w.emit("failed", &j, fmt.Sprintf("job %d: agent %s failed: %s", j.ID, j.Agent, j.Error), extra)
		w.syncTask(&j, StateFailed)
	}
}

// Sweep fails running jobs whose worker went silent. It never touches a job
// of a worker that is still alive.
func (w *Worker) Sweep() []Job {
	alive := w.Store.alive(time.Duration(w.Cfg.Run.AliveSeconds) * time.Second)
	var failed []Job
	err := w.Store.Update(func(d *storeDoc) (bool, error) {
		for _, x := range d.Jobs {
			if x.State != StateRunning || x.Worker == w.Name {
				continue
			}
			if _, ok := alive[x.Worker]; ok {
				continue
			}
			x.State, x.Finished = StateFailed, now()
			x.Error = fmt.Sprintf("abandoned: worker %s stopped during the job", x.Worker)
			failed = append(failed, *x)
		}
		return len(failed) > 0, nil
	})
	if err != nil {
		w.Logf("sweep: %v", err)
		return nil
	}
	for i := range failed {
		j := &failed[i]
		w.emit("failed", j, fmt.Sprintf("job %d: %s", j.ID, j.Error), map[string]any{"error": j.Error, "worker": j.Worker, "abandoned": true})
		w.syncTask(j, StateFailed)
	}
	return failed
}

// RefreshApprovals moves waiting jobs whose approval was stamped. It reports
// how many jobs moved.
func (w *Worker) RefreshApprovals() (int, error) {
	d, err := w.Store.Read()
	if err != nil {
		return 0, err
	}
	waiting := 0
	for _, j := range d.Jobs {
		if j.State == StatePending && j.Approval != 0 {
			waiting++
		}
	}
	if waiting == 0 {
		return 0, nil
	}
	states, err := w.Bus.approvalStates(w.Cfg.Gate.Requester)
	if err != nil {
		return 0, err
	}
	var moved []Job
	err = w.Store.Update(func(d *storeDoc) (bool, error) {
		for _, x := range d.Jobs {
			if x.State != StatePending || x.Approval == 0 {
				continue
			}
			switch st := states[x.Approval]; st {
			case "approved":
				x.State = StateQueued
			case "rejected", "withdrawn", "expired", "claimed":
				x.State, x.Finished = StateCancelled, now()
				x.Error = fmt.Sprintf("approval %d is %s", x.Approval, st)
			default:
				continue
			}
			moved = append(moved, *x)
		}
		return len(moved) > 0, nil
	})
	if err != nil {
		return 0, err
	}
	for i := range moved {
		j := &moved[i]
		if j.State == StateQueued {
			w.emit("queued", j, fmt.Sprintf("job %d: approval %d stamped, queued", j.ID, j.Approval), nil)
		} else {
			w.emit("cancelled", j, fmt.Sprintf("job %d: %s", j.ID, j.Error), map[string]any{"error": j.Error})
			w.syncTask(j, "planned")
		}
	}
	return len(moved), nil
}
