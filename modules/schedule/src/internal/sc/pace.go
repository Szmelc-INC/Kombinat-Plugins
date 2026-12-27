package sc

import (
	"fmt"
	"sort"
	"time"
)

// loc is the zone of the hours window and the daily cap; TZ sets it.
var loc = time.Local

func clock(hm string) (int, int) {
	var h, m int
	fmt.Sscanf(hm, "%d:%d", &h, &m)
	return h, m
}

// InHours reports whether t lies inside the window (local time).
func InHours(t time.Time, h Hours) bool {
	if h.From == h.To {
		return true
	}
	hm := t.In(loc).Format("15:04")
	if h.From < h.To {
		return hm >= h.From && hm < h.To
	}
	return hm >= h.From || hm < h.To
}

// NextOpen is the first moment at or after t inside the window.
func NextOpen(t time.Time, h Hours) time.Time {
	if InHours(t, h) {
		return t
	}
	l := t.In(loc)
	hh, mm := clock(h.From)
	open := time.Date(l.Year(), l.Month(), l.Day(), hh, mm, 0, 0, loc)
	if !open.After(t) {
		open = time.Date(l.Year(), l.Month(), l.Day()+1, hh, mm, 0, 0, loc)
	}
	return open
}

func localDay(t time.Time) string { return t.In(loc).Format("2006-01-02") }

// Gap is the least distance between two slots: the larger of
// pace.min_gap_minutes and an hour split by pace.per_hour.
func Gap(p Pace) time.Duration {
	g := (60 + p.PerHour - 1) / p.PerHour
	if p.MinGapMinutes > g {
		g = p.MinGapMinutes
	}
	return time.Duration(g) * time.Minute
}

// NextSlot is the first free moment at or after `after`: inside the hours,
// at least Gap away from every taken moment, on a local day that holds fewer
// than pace.per_day of them.
func NextSlot(after time.Time, taken []time.Time, c Config) time.Time {
	gap := Gap(c.Pace)
	ts := append([]time.Time(nil), taken...)
	sort.Slice(ts, func(i, j int) bool { return ts[i].Before(ts[j]) })
	perDay := map[string]int{}
	for _, t := range ts {
		perDay[localDay(t)]++
	}
	t := NextOpen(after.Truncate(time.Second), c.Hours)
	for guard := 0; guard < 5000; guard++ {
		if perDay[localDay(t)] >= c.Pace.PerDay {
			l := t.In(loc)
			t = NextOpen(time.Date(l.Year(), l.Month(), l.Day()+1, 0, 0, 0, 0, loc), c.Hours)
			continue
		}
		var clash time.Time
		hit := false
		for _, o := range ts {
			if d := o.Sub(t); d > -gap && d < gap {
				clash, hit = o, true
			}
		}
		if !hit {
			return t
		}
		t = NextOpen(clash.Add(gap), c.Hours)
	}
	return t
}

// taken lists the moments a new slot keeps its distance from: planned slots
// (only pinned ones when pinnedOnly) and sends of the last day.
func taken(d *storeDoc, now time.Time, except int64, pinnedOnly bool) []time.Time {
	var out []time.Time
	for _, s := range d.Slots {
		if s.ID == except {
			continue
		}
		if s.Status == StPlanned && (!pinnedOnly || s.Pinned) {
			if t, ok := parseStamp(s.At); ok {
				out = append(out, t)
			}
		}
		if t, ok := parseStamp(s.SentAt); ok && t.After(now.Add(-24*time.Hour)) {
			out = append(out, t)
		}
	}
	return out
}

// Counts are the sends the pace looks at.
type Counts struct {
	InFlight      int    `json:"in_flight"`
	WaitingStamp  int    `json:"waiting_stamp"`
	LastHour      int    `json:"last_hour"`
	Today         int    `json:"today"`
	LastSent      string `json:"last_sent,omitempty"`
	lastSentAt    time.Time
	hasLastSentAt bool
}

func count(d *storeDoc, now time.Time) Counts {
	var c Counts
	for _, s := range d.Slots {
		if s.Status == StSending {
			c.InFlight++
		}
		if s.Status == StSent {
			switch s.JobState {
			case "pending_approval":
				c.WaitingStamp++
			default:
				c.InFlight++
			}
		}
		t, ok := parseStamp(s.SentAt)
		if !ok {
			continue
		}
		if t.After(now.Add(-time.Hour)) {
			c.LastHour++
		}
		if localDay(t) == localDay(now) {
			c.Today++
		}
		if !c.hasLastSentAt || t.After(c.lastSentAt) {
			c.lastSentAt, c.hasLastSentAt, c.LastSent = t, true, s.SentAt
		}
	}
	return c
}

// Gate says why an automatic send cannot happen now; "" means it can.
func Gate(c Config, n Counts, now time.Time) string {
	switch c.Mode {
	case ModeOff:
		return "mode off: the schedule neither plans nor sends"
	case ModePlan:
		return "mode plan: only a send by hand goes out; set mode = \"auto\" to let the pace send"
	}
	if !InHours(now, c.Hours) {
		return fmt.Sprintf("now is not within hours %s–%s", c.Hours.From, c.Hours.To)
	}
	p := c.Pace
	if n.InFlight >= p.MaxInFlight {
		return fmt.Sprintf("in flight: %d of pace.max_in_flight %d", n.InFlight, p.MaxInFlight)
	}
	if n.WaitingStamp >= p.MaxWaitingStamp {
		return fmt.Sprintf("awaiting a stamp: %d of pace.max_waiting_stamp %d", n.WaitingStamp, p.MaxWaitingStamp)
	}
	if n.LastHour >= p.PerHour {
		return fmt.Sprintf("this hour: %d of pace.per_hour %d", n.LastHour, p.PerHour)
	}
	if n.Today >= p.PerDay {
		return fmt.Sprintf("today: %d of pace.per_day %d", n.Today, p.PerDay)
	}
	if n.hasLastSentAt && n.lastSentAt.After(now.Add(-time.Duration(p.MinGapMinutes)*time.Minute)) {
		return fmt.Sprintf("pace.min_gap_minutes %d: %d min since the previous send", p.MinGapMinutes, int(now.Sub(n.lastSentAt).Minutes()))
	}
	return ""
}
