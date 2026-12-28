package co

import (
	"bytes"
	"cmp"
	"encoding/json"
	"regexp"
	"slices"
	"time"
)

// Item is one message or one goal on its way to the other instance.
type Item struct {
	Seq     int64     `json:"seq"`
	Kind    string    `json:"kind"` // message or goal
	By      string    `json:"by"`
	Written time.Time `json:"written"`
	Text    string    `json:"text,omitempty"`
	Goal    string    `json:"goal,omitempty"`
	Title   string    `json:"title,omitempty"`
	State   string    `json:"state,omitempty"`
	Owner   string    `json:"owner,omitempty"` // sender, receiver or ""
	Version int64     `json:"version,omitempty"`
}

// Verdict answers one item: ok, no (with a reason from a closed list) or later.
type Verdict struct {
	Seq int64  `json:"seq"`
	Say string `json:"say"`
	Why string `json:"why,omitempty"`
}

// Doc is the body of a request and of its answer: both sides say what became
// of the items they got, and hand over what waits.
type Doc struct {
	Verdicts []Verdict `json:"verdicts"`
	Items    []Item    `json:"items"`
}

const (
	maxBody      = 256 << 10
	batchBytes   = 160 << 10
	batchItems   = 100
	maxVersion   = 1 << 40
	keptRefusals = 200
)

var (
	goalStates = []string{"open", "doing", "done", "dropped"}
	goalID     = regexp.MustCompile(`^[0-9a-f]{16}$`)
	reasons    = []string{"messages_off", "agents_off", "goals_off", "goals_see", "too_long", "invalid", "full"}
)

// encode writes JSON without the escapes meant for HTML, so that the longest
// message always fits into a request.
func encode(v any) []byte {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(v)
	return b.Bytes()
}

// outgoing is what waits for the peer, oldest first, as much as fits a request.
func (p *Peer) outgoing() []Item {
	items := []Item{}
	for _, m := range p.Messages {
		if m.Mine && m.State == waiting {
			items = append(items, Item{Seq: m.Seq, Kind: "message", By: m.By, Written: m.Written, Text: m.Text})
		}
	}
	if p.Allow.Goals != "off" {
		for _, g := range p.Goals {
			if g.Seq > 0 {
				owner := map[string]string{"me": "sender", "them": "receiver"}[g.Owner]
				items = append(items, Item{Seq: g.Seq, Kind: "goal", By: g.By, Written: g.Changed, Goal: g.ID, Title: g.Title, State: g.State, Owner: owner, Version: g.Version})
			}
		}
	}
	slices.SortFunc(items, func(a, b Item) int { return cmp.Compare(a.Seq, b.Seq) })
	size := 0
	for i, it := range items {
		if size += len(encode(it)); i > 0 && (size > batchBytes || i >= batchItems) {
			return items[:i]
		}
	}
	return items
}

// settle notes what the peer said about items sent to it.
func (p *Peer) settle(verdicts []Verdict) (sent, turnedDown int) {
	for _, v := range verdicts[:min(len(verdicts), 10*batchItems)] {
		if v.Say != "ok" && v.Say != "no" || v.Seq <= 0 {
			continue
		}
		why := ""
		if v.Say == "no" {
			if why = v.Why; !slices.Contains(reasons, why) {
				why = "invalid" // a peer's own words are not shown as a reason
			}
		}
		hit := false
		for i := range p.Messages {
			if m := &p.Messages[i]; m.Mine && m.State == waiting && m.Seq == v.Seq {
				m.State, m.Why, hit = delivered, why, true
				if why != "" {
					m.State = refused
				}
			}
		}
		for i := range p.Goals {
			if g := &p.Goals[i]; g.Seq == v.Seq {
				g.Seq, g.Why, hit = 0, why, true
			}
		}
		if hit && why == "" {
			sent++
		} else if hit {
			turnedDown++
		}
	}
	return
}

// accept takes items from the peer. An item is taken once: its number must be
// higher than every number taken before, so a repeated one is only confirmed.
func (p *Peer) accept(c Config, me string, items []Item, now time.Time) (verdicts []Verdict, messages, goals int) {
	verdicts = []Verdict{}
	if len(items) > batchItems {
		items = items[:batchItems]
	}
	if d := now.Sub(p.Hour); d >= time.Hour || d < 0 {
		p.Hour, p.HourUsed = now, 0
	}
	for _, it := range items {
		if it.Seq <= 0 {
			verdicts = append(verdicts, Verdict{it.Seq, "no", "invalid"})
			continue
		}
		if i := slices.IndexFunc(p.Refused, func(m mark) bool { return m.Seq == it.Seq }); i >= 0 {
			verdicts = append(verdicts, Verdict{it.Seq, "no", p.Refused[i].Why})
			continue
		}
		if it.Seq <= p.InSeq {
			verdicts = append(verdicts, Verdict{Seq: it.Seq, Say: "ok"})
			continue
		}
		if p.HourUsed >= c.Limits.ItemsPerHour {
			// The rest stays with the sender, in its order.
			verdicts = append(verdicts, Verdict{Seq: it.Seq, Say: "later"})
			break
		}
		p.HourUsed++
		p.InSeq = it.Seq
		why := ""
		if it.Kind == "message" {
			if why = p.takeMessage(c, it, now); why == "" {
				messages++
			}
		} else if it.Kind == "goal" {
			if why = p.takeGoal(me, it, now); why == "" {
				goals++
			}
		} else {
			why = "invalid"
		}
		if why != "" {
			p.Refused = append(p.Refused, mark{it.Seq, why})
			p.Refused = p.Refused[max(0, len(p.Refused)-keptRefusals):]
			verdicts = append(verdicts, Verdict{it.Seq, "no", why})
			continue
		}
		verdicts = append(verdicts, Verdict{Seq: it.Seq, Say: "ok"})
	}
	p.prune(c.Limits.KeptMessages)
	return
}

// writer reads the mark of an item. Whatever is not plainly a human's is an agent's.
func writer(by string) string {
	if by == byHuman {
		return byHuman
	}
	return byAgent
}

func (p *Peer) takeMessage(c Config, it Item, now time.Time) string {
	by, text := writer(it.By), clean(it.Text)
	switch {
	case !p.Allow.Messages:
		return "messages_off"
	case by == byAgent && !p.Allow.TheirAgents:
		return "agents_off"
	case len(it.Text) > c.Limits.MessageBytes:
		return "too_long"
	case text == "":
		return "invalid"
	}
	written := it.Written
	if written.After(now) || written.Year() < 2020 {
		written = now
	}
	p.add(Message{By: by, Text: text, Written: written.UTC(), At: now, State: received})
	return ""
}

func (p *Peer) takeGoal(me string, it Item, now time.Time) string {
	by, title := writer(it.By), oneLine(it.Title)
	owner, known := map[string]string{"sender": "them", "receiver": "me", "": ""}[it.Owner]
	g := p.goal(it.Goal)
	why := ""
	switch {
	case p.Allow.Goals == "off":
		return "goals_off"
	case !goalID.MatchString(it.Goal) || !known || !slices.Contains(goalStates, it.State) || it.Version < 1 || it.Version > maxVersion || title == "" || len([]rune(title)) > maxTitle:
		return "invalid"
	case p.Allow.Goals != "edit":
		why = "goals_see"
	case by == byAgent && !p.Allow.TheirAgents:
		why = "agents_off"
	}
	if why != "" {
		// Their copy differs now: this side's goal goes back as the newer one.
		if g != nil {
			g.Version, g.Mine, g.Seq = max(g.Version, it.Version)+1, true, p.nextSeq()
		}
		return why
	}
	if g == nil {
		if !p.roomForGoal() {
			return "full"
		}
		p.Goals = append(p.Goals, Goal{ID: it.Goal})
		g = &p.Goals[len(p.Goals)-1]
	} else if it.Version < g.Version || (it.Version == g.Version && (!g.Mine || p.ID < me)) {
		return "" // older than what is here; both sides settle ties by the higher key
	}
	*g = Goal{ID: it.Goal, Title: title, State: it.State, Owner: owner, Version: it.Version, By: by, Changed: now}
	return ""
}
