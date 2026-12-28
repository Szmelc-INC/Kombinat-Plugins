package po

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Request is one operation, from the api entrypoint or the command line.
type Request struct {
	Op     string  `json:"op"`
	Action *string `json:"action"`
	Actor  *string `json:"actor"`
	Risk   *int    `json:"risk"`
	Detail *string `json:"detail"`
	ID     *int64  `json:"id"`
	Events *int    `json:"events"`
}

// fields are what each operation takes.
var fields = map[string][]string{
	"check":   {"action", "actor", "risk"},
	"request": {"action", "actor", "risk", "detail"},
	"claim":   {"id", "action", "actor", "risk", "detail"},
	"preview": {"events"},
	"rules":   {},
}

func (r Request) check() error {
	allowed, ok := fields[r.Op]
	if !ok {
		return fail("invalid", "op must be check, request, claim, preview or rules")
	}
	for name, given := range map[string]bool{"action": r.Action != nil, "actor": r.Actor != nil, "risk": r.Risk != nil,
		"detail": r.Detail != nil, "id": r.ID != nil, "events": r.Events != nil} {
		if given && !slices.Contains(allowed, name) {
			return fail("invalid", "%s takes no %s", r.Op, name)
		}
	}
	if !slices.Contains(allowed, "action") {
		return nil
	}
	if r.Action == nil || !isAction(*r.Action) {
		return fail("invalid", "action must be a name such as mail.send (small letters, digits, - and _, parts with dots, at most %d bytes)", maxAction)
	}
	if r.Actor != nil && !actorRe.MatchString(*r.Actor) {
		return fail("invalid", "actor must be a name such as module:wiki")
	}
	if r.Risk != nil && (*r.Risk < 0 || *r.Risk > maxRisk) {
		return fail("invalid", "risk must be 0 to %d", maxRisk)
	}
	if slices.Contains(allowed, "detail") && (r.Detail == nil || trim(*r.Detail) == "") {
		return fail("invalid", "detail is required: the exact command, text or change to be stamped")
	}
	if slices.Contains(allowed, "id") && (r.ID == nil || *r.ID < 1) {
		return fail("invalid", "id must be the number of the approval")
	}
	return nil
}

func (r Request) question(c Config) Question {
	q := Question{Action: *r.Action, AskedBy: caller(), Risk: r.Risk}
	q.Actor, q.Vouched = q.AskedBy, c.vouches(q.AskedBy)
	if r.Actor != nil {
		q.Actor = *r.Actor
	}
	return q
}

// Outcome is the answer of check, request and claim. Start is the whole
// result in one word: only true means that the work may begin now.
type Outcome struct {
	Start bool `json:"start"`
	Answer
	Approval *Ticket `json:"approval,omitempty"`
}

// Ticket is the approval that belongs to an outcome.
type Ticket struct {
	ID         int64   `json:"id"`
	State      string  `json:"state"`
	ValidUntil *string `json:"valid_until,omitempty"`
}

func handle(ctx context.Context, r Request) (any, error) {
	if err := r.check(); err != nil {
		return nil, err
	}
	c, err := loadConfig()
	if err != nil {
		if r.Op != "check" {
			return nil, err
		}
		// The rules cannot be read, so nothing is allowed by them: ask.
		me := caller()
		a := Answer{Need: Stamp, Action: *r.Action, Actor: me, AskedBy: me, Risk: r.Risk, Rule: "config", Why: "the config is broken, so everything needs a stamp: " + err.Error()}
		if r.Actor != nil {
			a.Actor = *r.Actor
		}
		return Outcome{Answer: a}, nil
	}
	switch r.Op {
	case "check":
		a := c.Decide(r.question(c))
		return Outcome{Start: a.Need == Nothing, Answer: a}, nil
	case "request":
		return request(ctx, c, r)
	case "claim":
		return claim(ctx, c, r)
	case "preview":
		return preview(ctx, c, r)
	}
	return map[string]any{"config": c}, nil
}

// trim cuts what the approvals module cuts, so both hold the same text.
func trim(s string) string { return strings.Trim(s, " \t\n\r\x00\v") }

// stampText is what the human stamps: the question, the rule that asks for the
// stamp and the exact work. A claim builds it again and must get the same.
func stampText(a Answer, detail string) (title, text string) {
	risk := "unknown"
	if a.Risk != nil {
		risk = strconv.Itoa(*a.Risk)
	}
	title = fmt.Sprintf("%s for %s (risk %s)", a.Action, a.Actor, risk)
	text = fmt.Sprintf("Action: %s\nActor: %s\nAsked by: %s\nRisk: %s\nRule: %s: %s\n\n%s", a.Action, a.Actor, a.AskedBy, risk, a.Rule, a.Why, trim(detail))
	return title, text
}

// stampTier is the strictest tier of the approvals module, whatever the risk:
// a softer one could pass there without the human.
const stampTier = "exec"

// request asks the approvals module for the stamp that the rules demand.
func request(ctx context.Context, c Config, r Request) (any, error) {
	a := c.Decide(r.question(c))
	switch a.Need {
	case Nothing:
		return Outcome{Start: true, Answer: a}, nil
	case Never:
		return Outcome{Answer: a}, nil
	}
	title, text := stampText(a, *r.Detail)
	doc, err := approvals(ctx, c, map[string]any{"op": "request", "tier": stampTier, "title": title, "detail": text, "requester": requester(a.AskedBy)})
	if err != nil {
		return nil, err
	}
	if doc.Request.State != "pending" || doc.byRule() {
		_, err := approvals(ctx, c, map[string]any{"op": "withdraw", "id": doc.Request.ID, "by": requester(a.AskedBy), "reason": "no human would have stamped it"})
		more := ""
		if err != nil {
			more = "; taking the request back failed: " + err.Error()
		}
		return nil, fail("config", "%s let the request pass without the human: its gate.tiers must hold %q%s", c.Modules.Approvals, stampTier, more)
	}
	return Outcome{Answer: a, Approval: &Ticket{doc.Request.ID, doc.Request.State, doc.Request.ValidUntil}}, nil
}

// claim spends a stamp right before the work. The rules are asked again, and
// the stamped text must be the one this caller would ask for now.
func claim(ctx context.Context, c Config, r Request) (any, error) {
	a := c.Decide(r.question(c))
	switch a.Need {
	case Nothing:
		return Outcome{Start: true, Answer: a}, nil
	case Never:
		return Outcome{Answer: a}, nil
	}
	doc, err := approvals(ctx, c, map[string]any{"op": "show", "id": *r.ID})
	if err != nil {
		return nil, err
	}
	title, text := stampText(a, *r.Detail)
	got := doc.Request
	if got.ID != *r.ID || got.Tier != stampTier || got.Title != title || got.Detail != text {
		return nil, fail("conflict", "approval %d is not for this: another action, actor, risk or detail, or the rules changed since; ask again", *r.ID)
	}
	if doc.byRule() {
		return nil, fail("conflict", "approval %d was not stamped by the human", got.ID)
	}
	if doc.unchecked() {
		return nil, fail("conflict", "approval %d does not say who stamped it: %s must be version 0.2.0 or newer, where only the human stamps", got.ID, c.Modules.Approvals)
	}
	if got.State == "pending" {
		return Outcome{Answer: a, Approval: &Ticket{got.ID, got.State, got.ValidUntil}}, nil
	}
	doc, err = approvals(ctx, c, map[string]any{"op": "claim", "id": got.ID, "tier": stampTier, "digest": got.Digest, "by": requester(a.AskedBy)})
	if err != nil {
		return nil, err
	}
	if doc.Request.ID != got.ID || doc.Request.State != "claimed" {
		return nil, fmt.Errorf("%s did not claim approval %d", c.Modules.Approvals, got.ID)
	}
	return Outcome{Start: true, Answer: a, Approval: &Ticket{got.ID, doc.Request.State, doc.Request.ValidUntil}}, nil
}

// Group is what the rules say to all events of one kind.
type Group struct {
	Need   string    `json:"need"`
	Actor  string    `json:"actor"`
	Action string    `json:"action"`
	Risk   *int      `json:"risk"`
	Known  bool      `json:"known"`
	Rule   string    `json:"rule"`
	Why    string    `json:"why"`
	Count  int       `json:"count"`
	Last   time.Time `json:"last"`
}

// Preview is a dry run of the rules over the event log.
type Preview struct {
	Counted int            `json:"counted"`
	Skipped int            `json:"skipped"`
	Since   *time.Time     `json:"since"`
	Needs   map[string]int `json:"needs"`
	Groups  []Group        `json:"groups"`
	More    int            `json:"more_groups,omitempty"`
}

const (
	pageSize  = 200
	maxPages  = 50
	maxGroups = 200
)

// declared is the risk an event tells about itself; like a caller's word it only raises.
func declared(payload map[string]any) *int {
	n := -1
	switch t, _ := payload["tier"].(string); t {
	case "read":
		n = 0
	case "write":
		n = 1
	case "exec":
		n = 2
	}
	if f, ok := payload["risk"].(float64); ok && f == float64(int(f)) && f >= 0 && f <= maxRisk {
		n = max(n, int(f))
	}
	if n < 0 {
		return nil
	}
	return &n
}

func preview(ctx context.Context, c Config, r Request) (any, error) {
	if me := caller(); !c.human(me) {
		return nil, fail("forbidden", "preview reads the event log and is the human's: %s is not in gates.human_actors", me)
	}
	want := c.Preview.Events
	if r.Events != nil {
		want = *r.Events
	}
	if want < 1 || want > 5000 {
		return nil, fail("invalid", "events must be 1 to 5000")
	}
	p := Preview{Needs: map[string]int{Nothing: 0, Stamp: 0, Never: 0}, Groups: []Group{}}
	at := map[string]int{}
	before := int64(0)
	for page := 0; page < maxPages && p.Counted < want; page++ {
		q := url.Values{"limit": {strconv.Itoa(pageSize)}}
		if before > 0 {
			q.Set("before", strconv.FormatInt(before, 10))
		}
		var list []logEvent
		if err := busCall(ctx, "events.read", http.MethodGet, "/events?"+q.Encode(), nil, &list); err != nil {
			return nil, err
		}
		slices.Reverse(list) // newest first
		for _, e := range list {
			before = e.ID
			// A run says which module ran, not what was done; what a module did is in its own events.
			if e.Action == "core.module.run" || !isAction(e.Action) {
				p.Skipped++
				continue
			}
			if p.Counted == want {
				break
			}
			p.Counted++
			ts := e.TS
			p.Since = &ts
			a := c.Decide(Question{Action: e.Action, Actor: e.Actor, AskedBy: e.Actor, Risk: declared(e.Payload), Vouched: true})
			p.Needs[a.Need]++
			risk := "-"
			if a.Risk != nil {
				risk = strconv.Itoa(*a.Risk)
			}
			key := strings.Join([]string{e.Actor, e.Action, risk, a.Rule}, "\x00")
			i, ok := at[key]
			if !ok {
				i = len(p.Groups)
				at[key] = i
				p.Groups = append(p.Groups, Group{Need: a.Need, Actor: e.Actor, Action: e.Action, Risk: a.Risk, Known: a.Known, Rule: a.Rule, Why: a.Why, Last: e.TS})
			}
			p.Groups[i].Count++
		}
		if len(list) < pageSize {
			break
		}
	}
	slices.SortStableFunc(p.Groups, func(a, b Group) int {
		if d := strictness[b.Need] - strictness[a.Need]; d != 0 {
			return d
		}
		return b.Count - a.Count
	})
	if n := len(p.Groups); n > maxGroups {
		p.Groups, p.More = p.Groups[:maxGroups], n-maxGroups
	}
	return p, nil
}
