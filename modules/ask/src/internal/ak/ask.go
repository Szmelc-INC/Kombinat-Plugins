package ak

import (
	"errors"
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	// showBytes is how much of one answer a question shows; twelve of them,
	// escaped as JSON, stay under the core's output limit of 1 MiB.
	showBytes = 32000
	// keepBytes is how much of one answer is kept, for the same limit.
	keepBytes = 400000
	// sendGrace is how long an agent may stay unsent: longer than any run lives.
	sendGrace = 60 * time.Second
	// runBudget ends every call to another module before the core ends the run.
	runBudget = 28 * time.Second
	// workerNotFound is the worker's exit code for a job it does not have.
	workerNotFound = 3
)

// Agent is one agent that can be asked.
type Agent struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	Kind        string `json:"kind"`
	Model       string `json:"model,omitempty"`
	Place       string `json:"place"`
	Available   bool   `json:"available"`
	Missing     string `json:"missing,omitempty"`
}

// desk is one run of the module.
type desk struct {
	cfg   Config
	store store
	bus   *bus
	began time.Time
}

func newDesk() (*desk, error) {
	d := &desk{began: time.Now()}
	var err error
	if d.cfg, err = loadConfig(); err != nil {
		return nil, err
	}
	d.store, err = newStore()
	return d, err
}

// call opens the module bus when a command needs it: past questions stay
// readable without one.
func (d *desk) call() (*bus, error) {
	if d.bus == nil {
		b, err := newBus(d.began.Add(runBudget))
		if err != nil {
			return nil, err
		}
		d.bus = b
	}
	return d.bus, nil
}

// agents lists the agents of the fleet that answer without tools. The others may
// act on the machine or read files and the web, which a question never needs.
func (d *desk) agents() ([]Agent, []string, error) {
	b, err := d.call()
	if err != nil {
		return nil, nil, err
	}
	var doc struct {
		Agents   []fleetAgent `json:"agents"`
		Warnings []string     `json:"warnings"`
	}
	if err := b.decode(&doc, d.cfg.Modules.Fleet, "", "agents", "--all"); err != nil {
		return nil, nil, err
	}
	out := []Agent{}
	for _, a := range doc.Agents {
		if a.Tier != "read" || a.Access == "full" || a.Access == "look" || !nameRe.MatchString(a.Name) {
			continue
		}
		out = append(out, Agent{Name: a.Name, Description: line(a.Description, 300), Kind: line(a.Kind, 20), Model: line(a.Model, 130),
			Place: d.cfg.placeOf(a), Available: a.Found, Missing: line(a.Missing, 300)})
	}
	warnings := []string{}
	for _, w := range doc.Warnings {
		warnings = append(warnings, line(w, 300))
	}
	return out, warnings, nil
}

func cleanPrompt(p string, max int) (string, error) {
	p = strings.TrimSpace(p)
	switch {
	case p == "":
		return "", fail("invalid", "the question is empty")
	case !utf8.ValidString(p) || strings.ContainsRune(p, 0):
		return "", fail("invalid", "the question must be UTF-8 text")
	case len(p) > max:
		return "", fail("invalid", "the question is %d bytes; ask.prompt_max_bytes is %d", len(p), max)
	}
	return p, nil
}

// ask checks everything, keeps the question and gives it to the worker, one
// job per agent. An agent the worker refuses fails alone.
func (d *desk) ask(names []string, prompt string, share bool) (*Question, error) {
	prompt, err := cleanPrompt(prompt, d.cfg.Ask.PromptMaxBytes)
	if err != nil {
		return nil, err
	}
	var want []string
	for _, n := range names {
		if n = strings.TrimSpace(n); n != "" && !slices.Contains(want, n) {
			want = append(want, n)
		}
	}
	if len(want) == 0 || len(want) > d.cfg.Ask.MaxAgents {
		return nil, fail("invalid", "choose 1 to %d agents (ask.max_agents)", d.cfg.Ask.MaxAgents)
	}
	all, _, err := d.agents()
	if err != nil {
		return nil, err
	}
	q := &Question{Title: line(prompt, 100), Prompt: prompt, AskedBy: os.Getenv("KOMBINAT_ACTOR"), Created: now()}
	if q.AskedBy == "" {
		q.AskedBy = "local"
	}
	shared := []string{}
	for _, n := range want {
		i := slices.IndexFunc(all, func(a Agent) bool { return a.Name == n })
		switch {
		case i < 0:
			return nil, fail("invalid", "%q is not an agent of the fleet that answers without tools; see agents", line(n, 80))
		case !all[i].Available:
			return nil, fail("invalid", "%s cannot run here: %s", n, all[i].Missing)
		}
		if all[i].Place == placeShared {
			shared = append(shared, n)
		}
		q.Answers = append(q.Answers, &Answer{Agent: n, Model: all[i].Model, Place: all[i].Place, State: stateSending})
	}
	if len(shared) > 0 && !share {
		return nil, fail("invalid", "nothing was sent: %s shares questions with third parties; agree with --share (\"share\": true)", strings.Join(shared, ", "))
	}
	if err := d.store.add(q, d.cfg.History.Keep); err != nil {
		return nil, err
	}
	id := q.ID
	jobs := []int64{}
	for i, n := range want {
		got := d.send(n, prompt)
		if q, err = d.store.update(id, func(x *Question) error {
			a := x.Answers[i]
			a.State, a.Job, a.Approval, a.Error = got.State, got.Job, got.Approval, got.Error
			return nil
		}); err != nil {
			return nil, err
		}
		if got.State != stateFailed {
			jobs = append(jobs, got.Job)
		}
	}
	emit("asked", id, fmt.Sprintf("question %d went to %d of %d agents", id, len(jobs), len(want)),
		map[string]any{"question": id, "agents": want, "jobs": jobs, "shared": shared, "prompt_bytes": len(prompt)})
	return d.settle(q)
}

// send queues one job. The worker looks the agent up again, so the tier is
// checked on what it really froze.
func (d *desk) send(agent, prompt string) Answer {
	var j job
	if err := d.bus.decode(&j, d.cfg.Modules.Worker, prompt, "enqueue", agent, "--stdin"); err != nil {
		return Answer{State: stateFailed, Error: "not sent: " + line(err.Error(), 300)}
	}
	if j.Tier != "read" {
		msg := "refused: the agent is no longer read-tier"
		if _, _, err := d.bus.run(d.cfg.Modules.Worker, "", "cancel", strconv.FormatInt(j.ID, 10), "--reason", "ask uses read-tier agents only"); err != nil {
			msg += "; its job could not be cancelled: " + line(err.Error(), 200)
		}
		return Answer{State: stateFailed, Job: j.ID, Error: msg}
	}
	return Answer{State: known(j.State), Job: j.ID, Approval: j.Approval}
}

// known maps a state of the worker; one it may learn later counts as running.
func known(s string) string {
	switch s {
	case statePending, stateQueued, stateDone, stateFailed, stateCancelled:
		return s
	}
	return stateRunning
}

// settle closes a question whose last answer came in and says so once.
func (d *desk) settle(q *Question) (*Question, error) {
	if q.Finished != "" || q.status() == stillWaiting {
		return q, nil
	}
	first := false
	q, err := d.store.update(q.ID, func(x *Question) error {
		if first = x.Finished == ""; first {
			x.Finished = now()
		}
		return nil
	})
	if err != nil || !first {
		return q, err
	}
	done := 0
	for _, a := range q.Answers {
		if a.State == stateDone {
			done++
		}
	}
	emit("finished", q.ID, fmt.Sprintf("question %d: %d of %d agents answered", q.ID, done, len(q.Answers)),
		map[string]any{"question": q.ID, "answered": done, "failed": len(q.Answers) - done})
	return q, nil
}

// jobs reads the worker's newest jobs in one call; an older one is asked for
// by its number.
func (d *desk) jobs() (map[int64]job, error) {
	b, err := d.call()
	if err != nil {
		return nil, err
	}
	var list []job
	if err := b.decode(&list, d.cfg.Modules.Worker, "", "list", "--limit", "100"); err != nil {
		return nil, err
	}
	m := map[int64]job{}
	for _, j := range list {
		m[j.ID] = j
	}
	return m, nil
}

// news is what one look at the worker says about an open answer.
type news struct {
	Answer
	text string
}

// inquire asks the worker about one open answer; nil means nothing to say yet.
func (d *desk) inquire(q *Question, a *Answer, jobs map[int64]job) (*news, error) {
	lost := func(msg string) *news { return &news{Answer: Answer{State: stateFailed, Error: msg}} }
	gone := func(err error) bool {
		var r *refusal
		return errors.As(err, &r) && r.code == workerNotFound
	}
	if a.Job == 0 {
		if t, err := time.Parse(time.RFC3339, q.Created); err != nil || time.Since(t) > sendGrace {
			return lost("not sent: the run that asked was stopped"), nil
		}
		return nil, nil
	}
	id := strconv.FormatInt(a.Job, 10)
	j, ok := jobs[a.Job]
	if !ok {
		if err := d.bus.decode(&j, d.cfg.Modules.Worker, "", "show", id); gone(err) {
			return lost("the worker no longer has this job"), nil
		} else if err != nil {
			return nil, err
		}
	}
	n := &news{Answer: Answer{State: known(j.State), Approval: j.Approval, Started: j.Started, Finished: j.Finished, WallMS: j.WallMS, Error: line(j.Error, 500)}}
	if j.Limit {
		n.Limit, n.LimitUntil, n.Error = true, j.LimitUntil, limitText(j.LimitUntil)
	}
	if n.State != stateDone {
		return n, nil
	}
	out, cut, err := d.bus.run(d.cfg.Modules.Worker, "", "output", id)
	if gone(err) {
		return lost("the worker no longer has this answer"), nil
	} else if err != nil {
		return nil, err
	}
	text, long := head(strings.TrimSpace(printable(out)), keepBytes)
	n.text, n.Bytes, n.Truncated = text, len(text), cut || long || j.Truncated
	return n, nil
}

// limitText says that a usage limit stopped a job, and when it resets.
func limitText(until string) string {
	t, err := time.Parse(time.RFC3339, until)
	if err != nil {
		return "the usage limit of its service is used up; try again later"
	}
	return "the usage limit of its service is used up; it resets at " + t.Local().Format("2006-01-02 15:04")
}

// refresh asks the worker about the open answers of q and keeps what is new.
// What was learned before an error is kept too.
func (d *desk) refresh(q *Question, jobs map[int64]job) (*Question, error) {
	found := map[int]*news{}
	var trouble error
	for i, a := range q.Answers {
		if !a.open() {
			continue
		}
		n, err := d.inquire(q, a, jobs)
		if err != nil {
			trouble = err
			break
		}
		if n != nil && (n.State != a.State || n.Started != a.Started) {
			found[i] = n
		}
	}
	if len(found) == 0 {
		return q, trouble
	}
	fresh, err := d.store.update(q.ID, func(x *Question) error {
		for i, n := range found {
			a := x.Answers[i]
			if !a.open() || a.Job != q.Answers[i].Job {
				continue // another run was quicker
			}
			if n.State == stateDone {
				if err := d.store.write(d.store.textFile(x.ID, i), []byte(n.text)); err != nil {
					return err
				}
			}
			a.State, a.Error, a.Started, a.Finished = n.State, n.Error, n.Started, n.Finished
			a.Limit, a.LimitUntil = n.Limit, n.LimitUntil
			a.WallMS, a.Bytes, a.Truncated = n.WallMS, n.Bytes, n.Truncated
			if n.Approval != 0 {
				a.Approval = n.Approval
			}
		}
		return nil
	})
	if err != nil {
		return q, err
	}
	if fresh, err = d.settle(fresh); err != nil {
		return q, err
	}
	return fresh, trouble
}

// look reads one question with what is known now. Trouble at the worker is a
// note: what was kept is still shown.
func (d *desk) look(id int64) (*Question, error) {
	q, err := d.store.load(id)
	if err != nil {
		return nil, err
	}
	if q.status() == stillWaiting {
		jobs, err := d.jobs()
		if err == nil {
			q, err = d.refresh(q, jobs)
		}
		if err != nil {
			q.Note = line(err.Error(), 300)
		} else {
			d.reasons(q)
		}
	}
	for i, a := range q.Answers {
		if a.State != stateDone {
			continue
		}
		raw, err := os.ReadFile(d.store.textFile(id, i))
		if err != nil {
			a.Error = "the kept answer cannot be read"
		}
		a.Text, a.Cut = head(string(raw), showBytes)
	}
	q.State = q.status()
	return q, nil
}

const noWorker = "no worker is running"

// reasons says why open answers wait; the worker is asked only about its queue.
func (d *desk) reasons(q *Question) {
	queued := false
	for _, a := range q.Answers {
		if a.State == statePending && a.Approval != 0 {
			a.Wait = fmt.Sprintf("waits for approval %d", a.Approval)
		}
		queued = queued || a.State == stateQueued
	}
	if !queued {
		return
	}
	var doc struct {
		Workers []string `json:"workers"`
		Waiting []struct {
			ID     int64  `json:"id"`
			Reason string `json:"reason"`
		} `json:"waiting"`
	}
	if d.bus.decode(&doc, d.cfg.Modules.Worker, "", "status") != nil {
		return
	}
	for _, a := range q.Answers {
		if a.State != stateQueued {
			continue
		}
		for _, w := range doc.Waiting {
			if w.ID == a.Job {
				a.Wait = line(w.Reason, 200)
			}
		}
		if len(doc.Workers) == 0 {
			a.Wait = noWorker
		}
	}
}

// wait looks again until everybody answered, the time is over, or nothing can
// change soon: a human's stamp or a stopped worker may take hours.
func (d *desk) wait(id int64, seconds int) (*Question, error) {
	end := d.began.Add(time.Duration(seconds) * time.Second)
	pause := 500 * time.Millisecond
	for {
		q, err := d.look(id)
		if err != nil || q.State != stillWaiting || q.Note != "" {
			return q, err
		}
		soon := slices.ContainsFunc(q.Answers, func(a *Answer) bool {
			return a.open() && a.State != statePending && a.Wait != noWorker
		})
		if !soon || time.Now().Add(pause).After(end) {
			return q, nil
		}
		time.Sleep(pause)
		pause = min(pause*3/2, 3*time.Second)
	}
}

// list is the newest questions without prompts and answers. Open ones are
// brought up to date with one look at the worker.
func (d *desk) list(limit int) ([]*Question, error) {
	ids, err := d.store.ids()
	if err != nil {
		return nil, err
	}
	out := []*Question{}
	var jobs map[int64]job
	reach := true
	for _, id := range ids[:min(len(ids), limit)] {
		q, err := d.store.load(id)
		if err != nil {
			continue // a damaged or just forgotten file does not hide the rest
		}
		if q.status() == stillWaiting && reach && time.Since(d.began) < runBudget/2 {
			if jobs == nil {
				jobs, err = d.jobs()
			}
			if err == nil {
				q, err = d.refresh(q, jobs)
			}
			reach = err == nil
		}
		q.State, q.Prompt = q.status(), ""
		out = append(out, q)
	}
	return out, nil
}

// whole is one agent's answer in full.
func (d *desk) whole(id int64, agent string) (string, error) {
	q, err := d.look(id)
	if err != nil {
		return "", err
	}
	i := slices.IndexFunc(q.Answers, func(a *Answer) bool { return a.Agent == agent })
	if i < 0 {
		return "", fail("not_found", "question %d did not go to %q", id, line(agent, 80))
	}
	if a := q.Answers[i]; a.State != stateDone {
		return "", fail("not_found", "%s has no answer to question %d (%s)", agent, id, a.State)
	}
	raw, err := os.ReadFile(d.store.textFile(id, i))
	return string(raw), err
}

func now() string { return time.Now().UTC().Format(time.RFC3339) }
