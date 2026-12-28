package dc

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
)

var taskStates = []string{"idea", "planned", "queued", "running", "done", "failed", "dropped"}

// commandList is /kombinat with its subcommands. default_member_permissions "0"
// hides it from everyone but the server's administrators; the owner check below
// is what protects it.
func commandList(x texts) []map[string]any {
	sub := func(name string, opts ...map[string]any) map[string]any {
		m := map[string]any{"type": 1, "name": name, "description": x.t("command." + name)}
		if len(opts) > 0 {
			m["options"] = opts
		}
		return m
	}
	state := func(key string, list ...string) map[string]any {
		choices := []map[string]string{}
		for _, s := range list {
			choices = append(choices, map[string]string{"name": x.t("state." + s), "value": s})
		}
		return map[string]any{"type": 3, "name": "state", "description": x.t(key), "choices": choices}
	}
	return []map[string]any{{
		"name": "kombinat", "type": 1, "description": x.t("command.kombinat"), "default_member_permissions": "0",
		"options": []map[string]any{
			sub("status"),
			sub("waiting"),
			sub("tasks", state("command.tasks.state", taskStates...)),
			sub("add", map[string]any{"type": 3, "name": "title", "description": x.t("command.add.title"), "required": true, "max_length": titleMax},
				state("command.add.state", "idea", "planned")),
		},
	}}
}

type option struct {
	Name    string          `json:"name"`
	Value   json.RawMessage `json:"value"`
	Options []option        `json:"options"`
}

// text returns a string option; anything else reads as "".
func (o option) text(name string) string {
	var s string
	for _, c := range o.Options {
		if c.Name == name {
			_ = json.Unmarshal(c.Value, &s)
		}
	}
	return s
}

// labelled is one part of a submitted form: a label around its input.
type labelled struct {
	Component struct {
		CustomID string `json:"custom_id"`
		Value    string `json:"value"`
	} `json:"component"`
}

type interaction struct {
	ID            string `json:"id"`
	ApplicationID string `json:"application_id"`
	Type          int    `json:"type"`
	GuildID       string `json:"guild_id"`
	ChannelID     string `json:"channel_id"`
	Token         string `json:"token"`
	Member        struct {
		User struct {
			ID string `json:"id"`
		} `json:"user"`
	} `json:"member"`
	User    account `json:"user"` // instead of member in a direct message
	Message struct {
		ID string `json:"id"`
	} `json:"message"`
	Data struct {
		Name       string     `json:"name"`
		CustomID   string     `json:"custom_id"`
		Options    []option   `json:"options"`
		Components []labelled `json:"components"`
	} `json:"data"`
}

func (it *interaction) user() string {
	if it.GuildID == "" {
		return it.User.ID
	}
	return it.Member.User.ID
}

// owner is the one check of who and where, for every command, button and form: the
// configured server, the controls channel and a listed user id. Nobody else gets an answer.
func (a *app) owner(it *interaction) bool {
	a.mu.Lock()
	app := a.appID
	a.mu.Unlock()
	return app != "" && it.ApplicationID == app && it.GuildID == a.cfg.Discord.GuildID &&
		it.ChannelID == a.cfg.Channels.Controls && slices.Contains(a.cfg.Owner.IDs, it.user())
}

func (a *app) interaction(ctx context.Context, raw json.RawMessage) {
	it := &interaction{}
	if json.Unmarshal(raw, it) != nil {
		return
	}
	if !a.owner(it) && !a.pressable(it) {
		a.ignored(ctx, it.user(), it.GuildID, it.ChannelID)
		return
	}
	if !idRe.MatchString(it.ID) || it.Token == "" {
		a.logf("a command came without a usable id or token")
		return
	}
	go func() {
		select {
		case a.slots <- struct{}{}:
			defer func() { <-a.slots }()
			a.act(ctx, it)
		case <-ctx.Done():
		}
	}()
}

// ignored counts a stranger, and records each at most once an hour, so the owner
// can see a wrong id in the setup.
func (a *app) ignored(ctx context.Context, id, guild, channel string) {
	a.set(func(s *status) { s.Ignored++ })
	if !idRe.MatchString(id) {
		id = "unknown"
	}
	if a.first("ignored "+id, time.Hour) {
		matches := map[string]bool{"server": guild == a.cfg.Discord.GuildID, "channel": channel == a.cfg.Channels.Controls, "owner": slices.Contains(a.cfg.Owner.IDs, id)}
		go a.emit(ctx, "ignored", "discord", "Ignored the Discord user "+id, map[string]any{"user": id, "matches": matches})
	}
}

// Answer types of an interaction.
const (
	ansLater  = 5 // a private message that is filled in later
	ansUpdate = 6 // the pressed message changes later
	ansForm   = 9
)

// ack must reach Discord within three seconds. Nothing happens without it: a replayed
// or late interaction is refused there, so it cannot act twice.
func (a *app) ack(ctx context.Context, it *interaction, kind int, data any) bool {
	ctx, cancel := context.WithTimeout(ctx, 2900*time.Millisecond)
	defer cancel()
	body := map[string]any{"type": kind}
	if data != nil {
		body["data"] = data
	}
	err := a.rest.once(ctx, http.MethodPost, "interaction", "/interactions/"+it.ID+"/"+url.PathEscape(it.Token)+"/callback", false, body, nil)
	if err != nil {
		a.logf("a command got no answer in time and did nothing: %v", err)
	}
	return err == nil
}

// reply fills in the private answer, or changes the pressed message, and returns its id.
func (a *app) reply(ctx context.Context, it *interaction, m message) string {
	path := "/webhooks/" + it.ApplicationID + "/" + url.PathEscape(it.Token) + "/messages/@original"
	for try := 0; try < 3; try++ {
		var got struct {
			ID string `json:"id"`
		}
		err := a.rest.once(ctx, http.MethodPatch, "reply", path, false, m, &got)
		if err == nil {
			return got.ID
		}
		a.logf("answer not sent: %v", err)
		if final(err) || sleep(ctx, 2*time.Second) != nil {
			break
		}
	}
	return ""
}

func (a *app) say(title, text string, color int) message {
	return message{Embeds: []embed{{Title: title, Description: text, Color: color}}}
}

func (a *app) act(ctx context.Context, it *interaction) {
	later := map[string]any{"flags": ephemeral}
	verb, arg, _ := strings.Cut(it.Data.CustomID, ":")
	switch {
	case it.Type == 2 && it.Data.Name == "kombinat" && len(it.Data.Options) == 1:
		cmd := it.Data.Options[0]
		run := map[string]func(context.Context, option) message{"status": a.cmdStatus, "waiting": a.cmdWaiting, "tasks": a.cmdTasks, "add": a.cmdAdd}[cmd.Name]
		if run == nil || !a.ack(ctx, it, ansLater, later) {
			return
		}
		a.set(func(s *status) { s.Commands++ })
		a.emit(ctx, "command", "discord", "The owner used /kombinat "+cmd.Name, map[string]any{"command": cmd.Name, "user": it.user()})
		a.reply(ctx, it, run(ctx, cmd))
	case it.Type == 3 && verb == "review":
		if id, err := strconv.ParseInt(arg, 10, 64); err == nil && id > 0 && a.ack(ctx, it, ansLater, later) {
			a.review(ctx, it, id)
		}
	case it.Type == 3 && verb == "approve":
		if a.ack(ctx, it, ansUpdate, nil) {
			a.stamp(ctx, it, arg, "approve", "")
		}
	case it.Type == 3 && (verb == "confirm" || verb == "drop") && a.cfg.Chat.Enabled:
		if a.ack(ctx, it, ansUpdate, nil) {
			a.decide(ctx, it, arg, map[string]string{"confirm": "confirm", "drop": "reject"}[verb])
		}
	case it.Type == 3 && verb == "reject":
		if len(arg) > 64 {
			return
		}
		a.ack(ctx, it, ansForm, map[string]any{"custom_id": "reason:" + arg, "title": a.x.t("reject.title"),
			"components": []any{map[string]any{"type": 18, "label": a.x.t("reject.reason"),
				"component": map[string]any{"type": 4, "style": 2, "custom_id": "reason", "min_length": 1, "max_length": 500}}}})
	case it.Type == 5 && verb == "reason":
		if !a.ack(ctx, it, ansUpdate, nil) {
			return
		}
		reason := ""
		for _, l := range it.Data.Components {
			if l.Component.CustomID == "reason" {
				reason = strings.ReplaceAll(l.Component.Value, "\r\n", "\n")
			}
		}
		a.stamp(ctx, it, arg, "reject", reason)
	}
}

// ---- commands --------------------------------------------------------------------------

func (a *app) cmdStatus(ctx context.Context, _ option) message {
	var lines []string
	if mods, err := a.bus.modules(ctx); err == nil {
		n := 0
		for _, m := range mods {
			if m.Status == "running" {
				n++
			}
		}
		lines = append(lines, a.x.t("status.modules", "running", strconv.Itoa(n), "all", strconv.Itoa(len(mods))))
	}
	if _, n, err := a.bus.approvals(ctx, 1); err == nil {
		lines = append(lines, a.x.t("status.waiting", "count", strconv.Itoa(n)))
	} else {
		lines = append(lines, a.off("approvals", err))
	}
	for _, s := range []string{"running", "queued", "failed"} {
		list, err := a.bus.tasks(ctx, s)
		if err != nil {
			lines = append(lines, a.off("tasks", err))
			break
		}
		lines = append(lines, a.x.t("status.tasks."+s, "count", strconv.Itoa(len(list))))
	}
	return a.say(a.x.t("status.title"), strings.Join(lines, "\n"), colorPlain)
}

// off is the line for a module that did not answer; the reason stays in the local log.
func (a *app) off(module string, err error) string {
	a.logf("%v", err)
	return a.x.t("module.off", "module", module)
}

func (a *app) reviewButton(id int64) component {
	n := strconv.FormatInt(id, 10)
	return button(btnPrimary, a.x.t("button.review", "id", n), "review:"+n)
}

func (a *app) cmdWaiting(ctx context.Context, _ option) message {
	title := a.x.t("waiting.title")
	list, pending, err := a.bus.approvals(ctx, 10)
	if err != nil {
		return a.say(title, a.off("approvals", err), colorBad)
	}
	if pending == 0 {
		return a.say(title, a.x.t("waiting.none"), colorDone)
	}
	var lines []string
	var btns []component
	hidden := false
	for _, r := range list {
		line := fmt.Sprintf("**#%d** %s · %s", r.ID, quote(r.Tier, shortMax), quote(r.Requester, shortMax))
		if a.cfg.Share.Titles {
			line += "\n" + quote(r.Title, titleMax)
		}
		lines = append(lines, line)
		if slices.Contains(a.cfg.Approve.Tiers, r.Tier) {
			btns = append(btns, a.reviewButton(r.ID))
		} else {
			hidden = true
		}
	}
	if pending > len(list) {
		lines = append(lines, a.x.t("note.more", "count", strconv.Itoa(pending-len(list))))
	}
	if hidden {
		lines = append(lines, a.x.t("waiting.elsewhere"))
	}
	m := a.say(title, strings.Join(lines, "\n"), colorWait)
	m.Buttons = btns
	return m
}

func (a *app) cmdTasks(ctx context.Context, o option) message {
	title, state := a.x.t("tasks.title"), o.text("state")
	if state != "" && !slices.Contains(taskStates, state) {
		return a.say(title, a.x.t("tasks.refused"), colorBad)
	}
	list, err := a.bus.tasks(ctx, state)
	if err != nil {
		return a.say(title, a.off("tasks", err), colorBad)
	}
	if state == "" { // open work only
		list = slices.DeleteFunc(list, func(t task) bool { return t.Status == "done" || t.Status == "dropped" })
	}
	if len(list) == 0 {
		return a.say(title, a.x.t("tasks.none"), colorPlain)
	}
	var lines []string
	for i, t := range list {
		if i == 15 {
			lines = append(lines, a.x.t("note.more", "count", strconv.Itoa(len(list)-i)))
			break
		}
		lines = append(lines, a.taskLine(t))
	}
	return a.say(title, strings.Join(lines, "\n"), colorPlain)
}

func (a *app) taskLine(t task) string {
	line := fmt.Sprintf("**#%d**", t.ID)
	if slices.Contains(taskStates, t.Status) {
		line += " " + a.x.t("state."+t.Status)
	}
	if a.cfg.Share.Titles {
		line += " " + quote(t.Title, titleMax)
	}
	return line
}

func (a *app) cmdAdd(ctx context.Context, o option) message {
	title, state := a.x.t("tasks.title"), o.text("state")
	if state == "" {
		state = "idea"
	}
	if state != "idea" && state != "planned" {
		return a.say(title, a.x.t("tasks.refused"), colorBad)
	}
	t, err := a.bus.addTask(ctx, o.text("title"), state)
	var me moduleError
	if errors.As(err, &me) && me.Code == "invalid" {
		return a.say(title, a.x.t("tasks.refused"), colorBad)
	}
	if err != nil {
		return a.say(title, a.off("tasks", err), colorBad)
	}
	return a.say(a.x.t("tasks.added"), a.taskLine(t), colorDone)
}

// ---- approving ---------------------------------------------------------------------------

// review is one request as it was shown: its buttons work once, for one user, on
// one message, for a short time, and for exactly the text that was shown. It lives
// only in memory, so a restart ends it.
type review struct {
	id      int64
	digest  string
	tier    string
	user    string
	message string
	expires time.Time
}

// showable returns the whole request as Discord text, or the key of the reason why not.
func (a *app) showable(r approval) (text, why string) {
	switch {
	case !slices.Contains(a.cfg.Approve.Tiers, r.Tier):
		return "", "review.tier"
	case r.State != "pending":
		return "", "review.done"
	case !exact(r.Title) || !exact(r.Detail) || !exact(r.Subject) || strings.Contains(r.Subject, "`"):
		return "", "review.inexact"
	case hasSecret(r.Title) || hasSecret(r.Detail):
		return "", "review.secret"
	}
	head := a.x.t("review.head", "tier", "`"+r.Tier+"`", "requester", quote(r.Requester, 64))
	if r.Subject != "" {
		head += " · `" + r.Subject + "`"
	}
	text = head + "\n" + block(r.Title) + "\n" + a.x.t("review.detail") + "\n" + block(r.Detail)
	if size(text) > 4000 {
		return "", "review.long"
	}
	return text, ""
}

func (a *app) review(ctx context.Context, it *interaction, id int64) {
	title := a.x.t("review.title", "id", strconv.FormatInt(id, 10))
	if len(a.cfg.Approve.Tiers) == 0 { // an old button from before a change of the config
		a.reply(ctx, it, a.say(title, a.x.t("review.tier"), colorPlain))
		return
	}
	r, err := a.bus.approval(ctx, id)
	if err != nil {
		a.reply(ctx, it, a.say(title, a.off("approvals", err), colorBad))
		return
	}
	text, why := a.showable(r)
	if why != "" {
		a.reply(ctx, it, a.say(title, a.x.t(why), colorPlain))
		return
	}
	seconds := a.cfg.Approve.WindowSeconds
	n := &review{id: r.ID, digest: r.Digest, tier: r.Tier, user: it.user(), expires: time.Now().Add(time.Duration(seconds) * time.Second)}
	key := rand.Text()
	m := a.say(title, text, colorWait)
	m.Embeds[0].Footer = map[string]string{"text": a.x.t("review.footer", "bytes", strconv.Itoa(len(r.Detail)), "seconds", strconv.Itoa(seconds), "digest", r.Digest[:min(12, len(r.Digest))])}
	m.Buttons = []component{button(btnGreen, a.x.t("button.approve"), "approve:"+key), button(btnRed, a.x.t("button.reject"), "reject:"+key)}
	if n.message = a.reply(ctx, it, m); n.message == "" {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	for k, o := range a.reviews {
		if time.Now().After(o.expires) {
			delete(a.reviews, k)
		}
	}
	a.reviews[key] = n
}

// take spends a review: it is gone after the first try, whatever comes of it.
func (a *app) take(it *interaction, key string) *review {
	a.mu.Lock()
	defer a.mu.Unlock()
	n := a.reviews[key]
	if n == nil || n.user != it.user() || it.Message.ID != n.message {
		return nil
	}
	delete(a.reviews, key)
	if time.Now().After(n.expires) {
		return nil
	}
	return n
}

func (a *app) stamp(ctx context.Context, it *interaction, key, op, reason string) {
	n := a.take(it, key)
	if n == nil {
		a.reply(ctx, it, a.say("", a.x.t("stamp.expired"), colorPlain))
		return
	}
	title := a.x.t("review.title", "id", strconv.FormatInt(n.id, 10))
	if err := a.bus.stamp(ctx, op, n.id, n.digest, n.user, reason); err != nil {
		text := a.off("approvals", err)
		var me moduleError
		if errors.As(err, &me) {
			text = a.x.t("stamp.refused")
			if me.Code == "denied" {
				text = a.x.t("stamp.forbidden")
			}
		}
		a.reply(ctx, it, a.say(title, text, colorBad))
		return
	}
	verdict, color := "approved", colorDone
	if op == "reject" {
		verdict, color = "rejected", colorBad
	}
	a.emit(ctx, "stamped", fmt.Sprintf("approval/%d", n.id), fmt.Sprintf("The owner %s request #%d from Discord", verdict, n.id),
		map[string]any{"approval": n.id, "verdict": op, "tier": n.tier, "digest": n.digest, "user": n.user})
	a.reply(ctx, it, a.say(title, a.x.t("stamp."+verdict), color))
}
