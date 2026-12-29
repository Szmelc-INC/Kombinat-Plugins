package as

import (
	"regexp"
	"strings"
	"time"
)

// A usage limit is nothing the human did wrong: it passes by itself, so the words say when.

// used is the problem of a usage limit; until is when it resets, "" = nobody said.
func used(until string) problem { return problem{"limit", until} }

// fault names why no answer came. The worker (0.6.0) and the dispatcher say themselves that a limit stopped a job;
// with older ones the words of the error decide.
func (w work) fault(why string) problem {
	if w.Limit {
		return used(w.LimitUntil)
	}
	if n := len(w.Attempts); n > 0 && w.Attempts[n-1].JobState == "limited" {
		if a := w.Attempts[n-1]; !a.LimitGuess {
			return used(a.LimitUntil)
		}
		return used("")
	}
	if limitRe.MatchString(why) || strings.Contains(why, "is out") {
		return used("")
	}
	return problem{"agent", why}
}

// until is when a pool that is out can be used again, as far as the fleet knows; "" = it does not.
func (p pool) until() string {
	var t time.Time
	if p.Cooldown != nil {
		t = *p.Cooldown
	}
	for _, u := range p.Usage {
		if u.Blocks && u.Resets != nil && u.Resets.After(t) {
			t = *u.Resets
		}
	}
	if t.IsZero() {
		return ""
	}
	return stamp(t)
}

var capRe = regexp.MustCompile(`\b\d+ of \d+ jobs in `)

// capped reports a pool that is out by meter.caps, a cap the human set on the number of jobs.
func (p pool) capped() bool { return capRe.MatchString(p.Why) }

// say puts a problem into the reader's language.
func (p problem) say(c *Config, locale string, now time.Time) string {
	if p.key != "limit" {
		return tr(locale, "problem."+p.key, "why", c.line(p.why, 300))
	}
	t, err := time.Parse(time.RFC3339, p.why)
	if err != nil {
		return tr(locale, "problem.limit")
	}
	return tr(locale, "problem.limit.until", "when", moment(locale, t, now))
}

// moment is a time as one says it: the hour today, the day and the hour later.
func moment(locale string, t, now time.Time) string {
	t, now = t.Local(), now.Local()
	if t.Format(time.DateOnly) == now.Format(time.DateOnly) {
		return tr(locale, "when.today", "time", t.Format("15:04"))
	}
	day := t.Format("Jan 2")
	if locale == "pl" {
		day = t.Format("2.01")
	}
	return tr(locale, "when.day", "day", day, "time", t.Format("15:04"))
}
