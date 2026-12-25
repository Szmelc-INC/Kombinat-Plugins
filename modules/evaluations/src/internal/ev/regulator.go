package ev

import (
	"fmt"
	"math"
	"slices"
	"time"
)

// estimate is the mean verdict on an agent's work. The sensors settle only
// bad work, and a bounded judge sees only some of the rest, so a plain mean
// would punish every agent with unjudged work. The judged jobs stand for all
// the jobs the sensors left open, each group weighing what it holds.
type estimate struct {
	settled, judged, open int
	value                 *float64
	newest                int64
	fresh                 int
	evidence              []*Evaluation
	missing               string
}

// bySensors says that the sensors settled the job, whoever changed it later.
func (e *Evaluation) bySensors() bool { return e.Question == "" }

func (d *doc) estimate(c Config, agent string, now time.Time) estimate {
	var x estimate
	q := d.Quality[agent]
	if q == nil {
		q = &Quality{}
	}
	from := now.AddDate(0, 0, -c.Regulator.WindowDays)
	var bad, good float64
	for _, e := range d.Evaluations {
		if e.Agent != agent || !e.Counts || e.At.Before(from) {
			continue
		}
		if e.State != Settled {
			if e.At.After(q.Since) {
				x.open++
			}
			continue
		}
		if e.Seq <= q.SinceSeq {
			continue
		}
		if e.bySensors() {
			x.settled++
			bad += worth[e.Verdict]
		} else {
			x.judged++
			good += worth[e.Verdict]
		}
		x.newest = max(x.newest, e.Seq)
		if e.Seq > q.Seq {
			x.fresh++
		}
		x.evidence = append(x.evidence, e)
	}
	slices.SortFunc(x.evidence, func(a, b *Evaluation) int { return int(b.Seq - a.Seq) })
	rest := x.judged + x.open
	switch {
	case rest > 0 && x.judged < c.Regulator.MinSamples:
		x.missing = fmt.Sprintf("%d more verdicts on work the sensors left open", c.Regulator.MinSamples-x.judged)
	case rest == 0 && x.settled < c.Regulator.MinSamples:
		x.missing = fmt.Sprintf("%d more verdicts", c.Regulator.MinSamples-x.settled)
	default:
		if rest > 0 {
			good = good / float64(x.judged) * float64(rest)
		}
		v := math.Round((bad+good)/float64(x.settled+rest)*100) / 100
		x.value = &v
	}
	return x
}

// regulate moves the value of each agent that has enough fresh evidence and a
// new value far enough from the old one. Every move is one Change.
func (d *doc) regulate(c Config, now time.Time) []*Change {
	if !c.Regulator.Enabled {
		return nil
	}
	agents := []string{}
	for _, e := range d.Evaluations {
		if !slices.Contains(agents, e.Agent) {
			agents = append(agents, e.Agent)
		}
	}
	slices.Sort(agents)
	var made []*Change
	for _, agent := range agents {
		x := d.estimate(c, agent, now)
		if x.value == nil || x.fresh < c.Regulator.MinSamples {
			continue
		}
		q := d.Quality[agent]
		if q == nil {
			q = &Quality{}
			d.Quality[agent] = q
		}
		if q.Value != nil && math.Abs(*x.value-*q.Value) < c.Regulator.MinStep-1e-9 {
			continue
		}
		ch := &Change{Agent: agent, From: q.Value, To: x.value, Settled: x.settled, Judged: x.judged, Open: x.open, Evidence: []Proof{},
			Why: fmt.Sprintf("%d fresh verdicts: %d jobs settled by the sensors, %d others judged, %d still open", x.fresh, x.settled, x.judged, x.open)}
		for _, e := range x.evidence[:min(20, len(x.evidence))] {
			ch.Evidence = append(ch.Evidence, Proof{e.Job, e.Verdict, e.By})
		}
		q.Value, q.At, q.Seq = x.value, now, x.newest
		d.record(ch, now, c.Keep.Changes)
		made = append(made, ch)
	}
	return made
}

func (d *doc) record(ch *Change, now time.Time, keep int) {
	d.NextChange++
	ch.ID, ch.At = d.NextChange, now
	d.Changes = append(d.Changes, ch)
	if n := len(d.Changes) - keep; n > 0 {
		d.Changes = d.Changes[n:]
	}
}

// undo takes back an agent's newest change that still stands. The verdicts it
// rested on stop counting, or the regulator would make the same step again.
func (d *doc) undo(id int64, c Config, now time.Time) (*Change, error) {
	var target *Change
	for _, ch := range d.Changes {
		if ch.ID == id {
			target = ch
		}
	}
	if target == nil {
		return nil, fail("not_found", "no change %d", id)
	}
	if target.Undoes != 0 || target.Undone {
		return nil, fail("conflict", "change %d is undone, or an undo itself", id)
	}
	for _, ch := range d.Changes {
		if ch.Agent == target.Agent && ch.ID > id && ch.Undoes == 0 && !ch.Undone {
			return nil, fail("conflict", "change %d of %s came later: undo it first", ch.ID, ch.Agent)
		}
	}
	target.Undone = true
	q := d.Quality[target.Agent]
	back := &Change{Agent: target.Agent, From: target.To, To: target.From, Undoes: id, Evidence: target.Evidence,
		Why: fmt.Sprintf("change %d undone by the human; verdicts until now no longer count", id)}
	q.Value, q.At, q.Seq, q.SinceSeq, q.Since = target.From, now, d.NextSeq, d.NextSeq, now
	d.record(back, now, c.Keep.Changes)
	return back, nil
}
