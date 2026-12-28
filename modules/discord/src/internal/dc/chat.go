package dc

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// The chat: the owner writes to the bot, the assistant module answers and
// proposes actions, and the owner confirms or rejects them with a button.

const (
	// intentsChat brings messages of the server and direct messages. Neither is
	// privileged; Discord fills in the text only where the bot is mentioned or in
	// a direct message, all others come empty and are dropped.
	intentsChat = 1<<9 | 1<<12

	chatMax    = 4000 // characters the assistant takes
	chatBytes  = 8000
	chatParts  = 3                // messages one answer may fill
	partMax    = 3800             // characters of one part, under Discord's 4096
	asksMax    = 5                // proposals shown for one answer
	chatLook   = 10 * time.Second // between looks when no event comes
	chatGone   = time.Minute      // the assistant may be silent this long
	chatPeriod = 20 * time.Minute // the longest wait for one answer
)

// chat is chat.json: what a restart must not forget. It holds no text.
type chat struct {
	Open map[string]*waiting `json:"open"` // channel → the turn that is worked on
	Asks map[string]*ask     `json:"asks"` // button key → proposal
}

type waiting struct {
	Turn   string    `json:"turn"` // "" = the assistant did not take the sentence yet
	User   string    `json:"user"`
	Direct bool      `json:"direct"`
	At     time.Time `json:"at"`
}

// ask is one proposal as it was shown: its buttons work once, for one user, on
// one message, until the assistant's own time limit.
type ask struct {
	Action  string    `json:"action"`
	Digest  string    `json:"digest"`
	User    string    `json:"user"`
	Channel string    `json:"channel"`
	Message string    `json:"message"`
	Expires time.Time `json:"expires"`
}

// loadChat reads chat.json; a broken file only loses what was open.
func loadChat(data string) chat {
	var c chat
	if raw, err := os.ReadFile(filepath.Join(data, "chat.json")); err == nil && json.Unmarshal(raw, &c) != nil {
		c = chat{}
	}
	if c.Open == nil {
		c.Open = map[string]*waiting{}
	}
	if c.Asks == nil {
		c.Asks = map[string]*ask{}
	}
	return c
}

// change edits the chat's memory and writes it down.
func (a *app) change(f func(*chat)) {
	a.mu.Lock()
	defer a.mu.Unlock()
	f(&a.talk)
	if err := writeJSON(filepath.Join(a.data, "chat.json"), a.talk); err != nil {
		a.logf("chat.json: %v", err)
	}
}

type account struct {
	ID     string `json:"id"`
	Bot    bool   `json:"bot"`
	System bool   `json:"system"`
}

type chatMessage struct {
	ID        string    `json:"id"`
	ChannelID string    `json:"channel_id"`
	GuildID   string    `json:"guild_id"`
	WebhookID string    `json:"webhook_id"`
	Type      int       `json:"type"`
	Content   string    `json:"content"`
	Author    account   `json:"author"`
	Mentions  []account `json:"mentions"`
}

// heard takes a message only from the owner: in the controls channel when it
// mentions the bot, or as a direct message. Nobody else gets an answer.
func (a *app) heard(ctx context.Context, raw json.RawMessage) {
	m := &chatMessage{}
	if !a.cfg.Chat.Enabled || json.Unmarshal(raw, m) != nil {
		return
	}
	a.mu.Lock()
	bot := a.botID
	a.mu.Unlock()
	direct := m.GuildID == ""
	named := slices.ContainsFunc(m.Mentions, func(u account) bool { return u.ID == bot })
	// Only a plain message (0) or a reply (19) of a person who means the bot.
	if bot == "" || m.Author.Bot || m.Author.System || m.WebhookID != "" || m.Type != 0 && m.Type != 19 || !direct && !named {
		return
	}
	if !slices.Contains(a.cfg.Owner.IDs, m.Author.ID) ||
		!direct && (m.GuildID != a.cfg.Discord.GuildID || m.ChannelID != a.cfg.Channels.Controls) {
		a.ignored(ctx, m.Author.ID, m.GuildID, m.ChannelID)
		return
	}
	if !idRe.MatchString(m.ID) || !idRe.MatchString(m.ChannelID) {
		return
	}
	text := strings.TrimSpace(strings.NewReplacer("<@"+bot+">", "", "<@!"+bot+">", "").Replace(m.Content))
	a.chats.Go(func() {
		if a.ask(ctx, m, text, direct) {
			a.follow(ctx, m.ChannelID)
		}
	})
}

// ask hands one sentence to the assistant and reports whether an answer will come.
func (a *app) ask(ctx context.Context, m *chatMessage, text string, direct bool) bool {
	refuse := func(why string, color int) bool {
		_, _ = a.deliver(ctx, m.ChannelID, a.note("chat"+m.ID, why, color))
		return false
	}
	if text == "" {
		return refuse(a.x.t("chat.empty"), colorPlain)
	}
	if utf8.RuneCountInString(text) > chatMax || len(text) > chatBytes {
		return refuse(a.x.t("chat.refused"), colorBad)
	}
	free := false
	a.change(func(c *chat) {
		if free = c.Open[m.ChannelID] == nil; free {
			c.Open[m.ChannelID] = &waiting{User: m.Author.ID, Direct: direct, At: time.Now().UTC()}
		}
	})
	if !free {
		return refuse(a.x.t("chat.busy"), colorPlain)
	}
	turn, err := a.bus.ask(ctx, "discord:"+m.ChannelID, text, a.cfg.Output.Locale)
	if ctx.Err() != nil {
		return false // the next start says that the sentence was lost
	}
	if err != nil {
		a.change(func(c *chat) { delete(c.Open, m.ChannelID) })
		var me moduleError
		if errors.As(err, &me) {
			switch me.Code {
			case "busy":
				return refuse(a.x.t("chat.busy"), colorPlain)
			case "invalid":
				return refuse(a.x.t("chat.refused"), colorBad)
			case "forbidden":
				return refuse(a.x.t("chat.closed"), colorBad)
			}
		}
		return refuse(a.off("assistant", err), colorBad)
	}
	a.change(func(c *chat) { c.Open[m.ChannelID].Turn = turn })
	a.emit(ctx, "chat", "discord", "The owner wrote to the assistant from Discord", map[string]any{"user": m.Author.ID, "turn": turn, "direct": direct})
	return true
}

// resume goes on with the answers a restart interrupted.
func (a *app) resume(ctx context.Context) {
	if !a.cfg.Chat.Enabled {
		return
	}
	open := []string{}
	a.change(func(c *chat) {
		for ch, w := range c.Open {
			if !slices.Contains(a.cfg.Owner.IDs, w.User) || !w.Direct && ch != a.cfg.Channels.Controls {
				delete(c.Open, ch) // the config changed: this is no place for an answer any more
				continue
			}
			open = append(open, ch)
		}
	})
	for _, ch := range open {
		a.chats.Go(func() { a.follow(ctx, ch) })
	}
}

// nudge wakes the waiting answers when the assistant wrote that one is ready, so
// they need not ask all the time: every question is a line in the event log.
func (a *app) nudge(list []event) {
	if !slices.ContainsFunc(list, func(e event) bool { return e.Action == "assistant.answered" || e.Action == "assistant.failed" }) {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	for _, c := range a.wake {
		select {
		case c <- struct{}{}:
		default:
		}
	}
}

// follow waits for the open turn of a channel, shows that the bot is writing
// meanwhile, and delivers what came of it.
func (a *app) follow(ctx context.Context, channel string) {
	wake := make(chan struct{}, 1)
	a.mu.Lock()
	open := a.talk.Open[channel]
	if open == nil {
		a.mu.Unlock()
		return
	}
	w := *open
	a.wake[channel] = wake
	a.mu.Unlock()
	defer func() {
		a.mu.Lock()
		delete(a.wake, channel)
		a.mu.Unlock()
	}()
	finish := func(msgs ...message) {
		for _, m := range msgs {
			if _, err := a.deliver(ctx, channel, m); err != nil {
				return // stopped: the next start delivers it
			}
		}
		a.change(func(c *chat) { delete(c.Open, channel) })
	}
	end := func(text string) {
		finish(a.note("end "+channel+" "+strconv.FormatInt(w.At.UnixNano(), 10), text, colorBad))
	}
	if w.Turn == "" {
		end(a.x.t("chat.lost"))
		return
	}
	typing, stop := context.WithCancel(ctx)
	defer stop()
	go func(r *rest) {
		p := "/channels/" + channel + "/typing"
		for { // Discord shows it for ten seconds
			_ = r.call(typing, http.MethodPost, "POST "+p, p, nil, nil)
			if sleep(typing, 8*time.Second) != nil {
				return
			}
		}
	}(a.rest)
	var quiet time.Time
	for {
		t, err := a.bus.turn(ctx, w.Turn)
		var me moduleError
		switch {
		case ctx.Err() != nil:
			return
		case err == nil && (t.State == "done" || t.State == "failed"):
			stop()
			finish(a.answer(t, channel, w.User)...)
			return
		case err == nil:
			quiet = time.Time{}
		case errors.As(err, &me) && me.Code == "not_found":
			end(a.x.t("chat.lost"))
			return
		case quiet.IsZero():
			quiet = time.Now()
		case time.Since(quiet) > chatGone:
			end(a.off("assistant", err))
			return
		}
		if time.Since(w.At) > chatPeriod {
			end(a.x.t("chat.slow"))
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-wake:
		case <-time.After(chatLook):
		}
	}
}

// answer turns a finished turn into messages.
func (a *app) answer(t turn, channel, user string) []message {
	text, color := plain(t.Answer), colorPlain
	if t.State == "failed" {
		text, color = a.x.t("chat.failed"), colorBad
	}
	if p := plain(t.Problem); p != "" {
		text = strings.TrimSpace(text + "\n\n" + p)
	}
	if text == "" {
		text = a.x.t("chat.nothing")
	}
	var out []message
	for i, part := range split(text, partMax) {
		if i == chatParts {
			out = append(out, a.note(t.Turn+" cut", a.x.t("chat.cut"), colorPlain))
			break
		}
		out = append(out, a.note(t.Turn+" "+strconv.Itoa(i), part, color))
	}
	for i, act := range t.Actions {
		if i == asksMax {
			out = append(out, a.note(t.Turn+" more", a.x.t("chat.more", "count", strconv.Itoa(len(t.Actions)-i)), colorPlain))
			break
		}
		out = append(out, a.proposal(act, channel, user))
	}
	return out
}

// note is a message Discord takes only once within some minutes, so a restart
// between sending and writing down does not repeat it.
func (a *app) note(id, text string, color int) message {
	m := a.say("", text, color)
	sum := sha256.Sum256([]byte(id))
	m.Nonce = hex.EncodeToString(sum[:12])
	return m
}

// proposal shows one action. Confirm is offered only when the text stands there
// whole and exactly as the assistant has it.
func (a *app) proposal(act action, channel, user string) message {
	body := act.Title
	if act.Details != "" {
		body += "\n" + act.Details
	}
	key := askKey(act, channel)
	fill := func(text string, color int) message {
		m := a.note("ask "+key, text, color)
		m.Embeds[0].Title = a.x.t("chat.action")
		return m
	}
	// A proposal with a result is confirmed already and being carried out.
	if act.State != "proposed" || act.Result != "" {
		return fill(split(plain(body), 2000)[0]+"\n"+a.outcome(act), colorPlain)
	}
	head := a.x.t("chat.risk.high")
	if act.Risk == "low" {
		head = a.x.t("chat.risk.low")
	}
	text := head + "\n" + block(body)
	whole := exact(body) && !hasSecret(body) && !pathRe.MatchString(body) && act.Digest != "" && size(text) <= partMax
	if !whole {
		text = head + "\n" + split(plain(body), 3000)[0] + "\n" + a.x.t("chat.elsewhere")
	}
	m := fill(text, colorWait)
	m.Embeds[0].Footer = map[string]string{"text": a.x.t("chat.footer", "digest", clip(act.Digest, 12))}
	m.Embeds[0].Timestamp = act.Expires.UTC().Format(time.RFC3339)
	if whole {
		m.Buttons = append(m.Buttons, button(btnGreen, a.x.t("button.confirm"), "confirm:"+key))
	}
	m.Buttons = append(m.Buttons, button(btnRed, a.x.t("button.drop"), "drop:"+key))
	m.Key, m.Ask = key, &ask{Action: act.ID, Digest: act.Digest, User: user, Channel: channel, Expires: act.Expires}
	return m
}

// askKey names a proposal's buttons. It is no secret: the user, the channel and
// the message of a press are checked. The same proposal has the same key after a restart.
func askKey(act action, channel string) string {
	sum := sha256.Sum256([]byte(strings.Join([]string{act.ID, act.Digest, channel}, "\x00")))
	return hex.EncodeToString(sum[:16])
}

// asked keeps the proposal of a message Discord has taken as message id.
func (a *app) asked(m message, id string) {
	if m.Ask == nil || id == "" {
		return
	}
	n := *m.Ask
	n.Message = id
	a.change(func(c *chat) {
		for k, o := range c.Asks {
			if time.Now().After(o.Expires) {
				delete(c.Asks, k)
			}
		}
		c.Asks[m.Key] = &n
	})
}

// outcome says what became of an action.
func (a *app) outcome(act action) string {
	state := act.State
	if !slices.Contains([]string{"done", "failed", "rejected", "expired"}, state) {
		state = "proposed"
	}
	text := a.x.t("chat.state." + state)
	if r := plain(act.Result); r != "" {
		text += "\n" + split(r, 1500)[0]
	}
	return text
}

// pressable reports a button of the chat pressed by the owner in a direct message,
// where there is no server and no controls channel. Everything else goes through owner.
func (a *app) pressable(it *interaction) bool {
	a.mu.Lock()
	app := a.appID
	a.mu.Unlock()
	verb, _, _ := strings.Cut(it.Data.CustomID, ":")
	return a.cfg.Chat.Enabled && app != "" && it.ApplicationID == app && it.Type == 3 && (verb == "confirm" || verb == "drop") &&
		it.GuildID == "" && it.Member.User.ID == "" && slices.Contains(a.cfg.Owner.IDs, it.User.ID)
}

// decide spends a proposal: its buttons are gone after the first press, whatever comes of it.
func (a *app) decide(ctx context.Context, it *interaction, key, op string) {
	var n *ask
	a.change(func(c *chat) {
		if o := c.Asks[key]; o != nil && o.User == it.user() && o.Channel == it.ChannelID && o.Message != "" && o.Message == it.Message.ID {
			delete(c.Asks, key)
			if time.Now().Before(o.Expires) {
				n = o
			}
		}
	})
	title := a.x.t("chat.action")
	if n == nil {
		a.reply(ctx, it, a.say(title, a.x.t("chat.expired"), colorPlain))
		return
	}
	act, err := a.bus.decide(ctx, op, n.Action, n.Digest)
	if err != nil {
		a.logf("%v", err)
		text := a.x.t("chat.unclear")
		var me moduleError
		if errors.As(err, &me) {
			switch me.Code {
			case "forbidden":
				text = a.x.t("chat.forbidden")
			case "conflict", "not_found":
				text = a.x.t("chat.expired")
			}
		}
		a.reply(ctx, it, a.say(title, text, colorBad))
		return
	}
	a.emit(ctx, "decided", "action/"+clip(n.Action, 80), "The owner answered a proposal of the assistant from Discord",
		map[string]any{"action": n.Action, "verdict": op, "state": act.State, "digest": n.Digest, "user": n.User})
	color := colorPlain
	switch act.State {
	case "done":
		color = colorDone
	case "failed":
		color = colorBad
	}
	a.reply(ctx, it, a.say(title, split(plain(act.Title), 1500)[0]+"\n"+a.outcome(act), color))
}

// ---- what the bot asks of the assistant ---------------------------------------------------

type action struct {
	ID      string    `json:"id"`
	Title   string    `json:"title"`
	Details string    `json:"details"`
	Risk    string    `json:"risk"`
	State   string    `json:"state"`
	Result  string    `json:"result"`
	Digest  string    `json:"digest"`
	Expires time.Time `json:"expires"`
}

type turn struct {
	Turn    string   `json:"turn"`
	State   string   `json:"state"`
	Answer  string   `json:"answer"`
	Problem string   `json:"problem"`
	Actions []action `json:"actions"`
}

func (b *bus) ask(ctx context.Context, conversation, text, locale string) (string, error) {
	var out turn
	err := b.call(ctx, "assistant", map[string]any{"op": "say", "conversation": conversation, "text": text, "locale": locale}, &out)
	if err == nil && out.Turn == "" {
		err = errors.New("assistant: no turn in the answer")
	}
	return out.Turn, err
}

func (b *bus) turn(ctx context.Context, id string) (turn, error) {
	var out turn
	err := b.call(ctx, "assistant", map[string]any{"op": "turn", "turn": id}, &out)
	out.Turn = id
	return out, err
}

// decide confirms exactly the text behind digest, or rejects the action.
func (b *bus) decide(ctx context.Context, op, id, digest string) (action, error) {
	req := map[string]any{"op": op, "action": id}
	if op == "confirm" {
		req["digest"] = digest
	}
	var out struct {
		Action action `json:"action"`
	}
	err := b.call(ctx, "assistant", req, &out)
	return out.Action, err
}

// ---- foreign text of several lines ----------------------------------------------------------

// plain keeps the lines of a foreign text and takes its power away: secret shapes
// and paths are masked, and every sign Discord would read as a mention, a link or
// formatting is escaped. Only * stays: bold text and lists do no harm.
func plain(s string) string {
	for _, re := range secretRes {
		s = re.ReplaceAllString(s, "[redacted]")
	}
	s = pathRe.ReplaceAllString(s, "$1[path]")
	var b strings.Builder
	for _, r := range s {
		switch {
		case r == '\n':
			b.WriteRune(r)
		case unicode.IsSpace(r):
			b.WriteByte(' ')
		case !shown(r):
		case strings.ContainsRune("\\_~`|<>[]()#@/", r):
			b.WriteByte('\\')
			b.WriteRune(r)
		default:
			b.WriteRune(r)
		}
	}
	return strings.TrimSpace(b.String())
}

// split cuts a text into parts of at most max characters, at a line or a space
// where it can. It always returns at least one part.
func split(s string, max int) []string {
	var out []string
	for size(s) > max {
		cut, n := 0, 0
		for i, r := range s {
			n++
			if r > 0xffff {
				n++
			}
			if n > max {
				cut = i
				break
			}
		}
		if i := strings.LastIndexByte(s[:cut], '\n'); i > cut/2 {
			cut = i
		} else if i := strings.LastIndexByte(s[:cut], ' '); i > cut/2 {
			cut = i
		} else if back := cut - len(strings.TrimRight(s[:cut], `\`)); back%2 == 1 {
			cut-- // never between a backslash and its sign
		}
		out = append(out, strings.TrimSpace(s[:cut]))
		s = strings.TrimSpace(s[cut:])
	}
	return append(out, s)
}
