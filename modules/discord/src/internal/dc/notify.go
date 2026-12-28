package dc

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
)

type cursor struct {
	After int64 `json:"after"`
	// Turns are the open jobs behind sentences to the assistant.
	Turns []int64 `json:"turns,omitempty"`
}

// turnJob reports an event of a job that only answers a sentence to the assistant:
// the answer itself is the news. Only the event that queues a job has its title, and
// its actor is whoever asked the worker.
func (c *cursor) turnJob(e event) bool {
	id, _ := e.Payload["job"].(float64)
	if !strings.HasPrefix(e.Action, "worker.") || id < 1 {
		return false
	}
	job := int64(id)
	if e.Action == "worker.enqueued" {
		by, _ := e.Payload["requested_by"].(string)
		if (by == "module:assistant" || by == "module:dispatcher") && strings.Contains(e.Summary, " queued: assistant turn ") {
			c.Turns = append(c.Turns, job)
			c.Turns = c.Turns[max(0, len(c.Turns)-200):]
		}
	}
	i := slices.Index(c.Turns, job)
	if i < 0 {
		return false
	}
	if e.Action == "worker.done" || e.Action == "worker.failed" || e.Action == "worker.cancelled" {
		c.Turns = slices.Delete(c.Turns, i, i+1)
	}
	return true
}

const (
	// perMessage embeds of our size stay under Discord's 6000 characters a message.
	perMessage = 8
	// perBatch is the most embeds one look sends to a channel; the rest is counted.
	perBatch = 24

	titleMax  = 200
	shortMax  = 60
	fieldsMax = 5

	colorPlain = 0x5b6470
	colorWait  = 0xd9a441
	colorBad   = 0xc0392b
	colorDone  = 0x2e8b57
)

// notify follows the event log and sends what the config lists. The position is
// kept after sending, so a restart may repeat a message but never loses one.
func (a *app) notify(ctx context.Context) error {
	path := filepath.Join(a.data, "cursor.json")
	var cur cursor
	known := false
	if raw, err := os.ReadFile(path); err == nil {
		known = json.Unmarshal(raw, &cur) == nil
	}
	keep := func() {
		if err := writeJSON(path, cur); err != nil {
			a.logf("cursor: %v", err)
		}
	}
	for {
		newest, err := a.bus.latest(ctx)
		if err == nil {
			// The first start tells nothing old; a log that began anew restarts the position.
			if !known || newest < cur.After {
				cur.After, cur.Turns = newest, nil
			}
			break
		}
		a.logf("%v", err)
		if err := sleep(ctx, 10*time.Second); err != nil {
			return err
		}
	}
	keep()
	for {
		list, err := a.bus.after(ctx, cur.After)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err != nil {
			a.logf("%v", err)
			if err := sleep(ctx, 10*time.Second); err != nil {
				return err
			}
			continue
		}
		if len(list) == 0 {
			continue
		}
		a.nudge(list)
		last := list[len(list)-1].ID
		list = slices.DeleteFunc(list, cur.turnJob)
		for channel, msgs := range a.batch(ctx, list) {
			for _, m := range msgs {
				if _, err := a.deliver(ctx, channel, m); err != nil {
					return err
				}
			}
		}
		cur.After = last
		keep()
	}
}

// deliver sends one message and tries again while Discord cannot be reached. A
// message Discord refuses is dropped: repeating it would block all later ones.
// It returns the id of the message, "" when it was dropped.
func (a *app) deliver(ctx context.Context, channel string, m message) (string, error) {
	wait := 2 * time.Second
	for {
		id, err := a.rest.send(ctx, channel, m)
		switch {
		case err == nil:
			a.asked(m, id)
			a.set(func(s *status) { s.Sent++ })
			return id, nil
		case ctx.Err() != nil:
			return "", ctx.Err()
		case badToken(err):
			return "", fatal{"Discord refused the bot token", true}
		case final(err):
			a.logf("message to channel %s dropped: %v", channel, err)
			a.set(func(s *status) { s.LastError = fmt.Sprintf("channel %s: %v", channel, err) })
			return "", nil
		}
		a.logf("message to channel %s waits: %v", channel, err)
		if err := sleep(ctx, wait); err != nil {
			return "", err
		}
		wait = min(wait*2, 5*time.Minute)
	}
}

// batch turns events into messages per channel.
func (a *app) batch(ctx context.Context, list []event) map[string][]message {
	shown, more, old := map[string]int{}, map[string]int{}, map[string]int{}
	out := map[string][]message{}
	for _, e := range list {
		kind, channel := a.kind(e)
		if channel == "" {
			continue
		}
		if m := a.cfg.Notify.MaxAgeMinutes; m > 0 && time.Since(e.TS) > time.Duration(m)*time.Minute {
			old[channel]++
			continue
		}
		if shown[channel] == perBatch {
			more[channel]++
			continue
		}
		if shown[channel]%perMessage == 0 {
			out[channel] = append(out[channel], message{})
		}
		shown[channel]++
		m := &out[channel][len(out[channel])-1]
		m.Embeds = append(m.Embeds, a.embed(ctx, kind, e))
		if r := request(e); r != nil && slices.Contains(a.cfg.Approve.Tiers, r.Tier) {
			m.Buttons = append(m.Buttons, a.reviewButton(r.ID))
		}
	}
	for ch, n := range more {
		out[ch] = append(out[ch], a.say("", a.x.t("note.more", "count", strconv.Itoa(n)), colorPlain))
	}
	for ch, n := range old {
		out[ch] = append(out[ch], a.say("", a.x.t("note.old", "count", strconv.Itoa(n)), colorPlain))
	}
	return out
}

// kind says which list an event is on and where it goes; "" = nowhere.
func (a *app) kind(e event) (kind, channel string) {
	n := a.cfg.Notify
	switch {
	case e.Actor == "module:discord":
		return "", ""
	case slices.Contains(n.Waiting, e.Action):
		if e.Action == "approvals.request" && request(e) == nil {
			return "", "" // approved by policy at once: nothing waits
		}
		return "waiting", a.cfg.Channels.Controls
	case slices.Contains(n.Failures, e.Action):
		return "failed", a.cfg.Channels.Logs
	case slices.Contains(n.Finished, e.Action):
		return "finished", a.cfg.Channels.Logs
	}
	return "", ""
}

// request reads a waiting approval from its event; nil for anything else.
func request(e event) *approval {
	if e.Action != "approvals.request" {
		return nil
	}
	raw, _ := json.Marshal(e.Payload["request"])
	var r approval
	if json.Unmarshal(raw, &r) != nil || r.ID < 1 || r.State != "pending" {
		return nil
	}
	return &r
}

// embed shows an event from a closed list of its fields. The summary, errors and
// details are never sent: they may hold prompts, answers and paths.
func (a *app) embed(ctx context.Context, kind string, e event) embed {
	out := embed{Title: a.x.t("kind." + kind), Color: map[string]int{"waiting": colorWait, "failed": colorBad, "finished": colorDone}[kind],
		Timestamp: e.TS.UTC().Format(time.RFC3339)}
	src := e.Payload
	title, _ := src["title"].(string)
	if r := request(e); r != nil {
		title, src = r.Title, map[string]any{"tier": r.Tier, "requester": r.Requester}
	}
	if a.cfg.Share.Titles {
		if n, ok := src["task"].(float64); ok && title == "" && n >= 1 {
			title = a.bus.taskTitle(ctx, int64(n))
		}
		if title != "" {
			out.Description = quote(title, titleMax)
		}
	}
	add := func(key, v string) {
		if v != "" && len(out.Fields) < fieldsMax {
			out.Fields = append(out.Fields, field{a.x.t("field." + key), quote(v, shortMax), true})
		}
	}
	add("what", e.Action)
	add("subject", e.Subject)
	for _, k := range []string{"requester", "agent", "tier", "task", "exit_code"} {
		switch v := src[k].(type) {
		case string:
			add(k, v)
		case float64:
			add(k, strconv.FormatFloat(v, 'f', -1, 64))
		}
	}
	return out
}
