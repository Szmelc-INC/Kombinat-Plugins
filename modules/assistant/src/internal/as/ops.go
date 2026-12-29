package as

import (
	"crypto/subtle"
	"encoding/json"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
)

// request is one call; every op uses the fields it names in MODULE.md.
type request struct {
	Op           string `json:"op"`
	Conversation string `json:"conversation"`
	Text         string `json:"text"`
	Locale       string `json:"locale"`
	Turn         string `json:"turn"`
	Action       string `json:"action"`
	Digest       string `json:"digest"`
}

const (
	maxRequest = 256 << 10
	// confirmWait is how long a confirmation waits for its deed; the core ends the run after 30 seconds.
	confirmWait = 22 * time.Second
	begunWait   = 8 * time.Second
)

var ops = []string{"say", "turn", "confirm", "reject", "forget", "talks", "history", "status", "config"}

// actionView is an action as a caller sees it.
type actionView struct {
	ID      string `json:"id"`
	Kind    string `json:"kind"`
	Title   string `json:"title"`
	Details string `json:"details"`
	Risk    string `json:"risk"`
	State   string `json:"state"`
	Result  string `json:"result"`
	Digest  string `json:"digest"`
	Expires string `json:"expires"`
}

func (a *Action) view(l string) actionView {
	v := actionView{a.ID, a.Kind, a.Title, a.Details, a.Risk, a.State, a.Result, a.Digest, a.Expires}
	if a.State == actConfirmed || a.State == actRunning {
		v.State, v.Result = actProposed, tr(l, "result.running")
	}
	return v
}

type turnView struct {
	Turn    string       `json:"turn"`
	State   string       `json:"state"`
	Answer  string       `json:"answer"`
	Speech  string       `json:"speech"`
	Actions []actionView `json:"actions"`
	Problem string       `json:"problem"`
	// Only in history.
	Text    string `json:"text,omitempty"`
	By      string `json:"by,omitempty"`
	Created string `json:"created_at,omitempty"`
}

func (x *Turn) view() turnView {
	v := turnView{Turn: x.ID, State: x.State, Answer: x.Answer, Speech: x.Speech, Actions: []actionView{}, Problem: x.Problem}
	for _, a := range x.Actions {
		v.Actions = append(v.Actions, a.view(x.Locale))
	}
	return v
}

func handle(q request) (any, error) {
	if !slices.Contains(ops, q.Op) {
		return nil, fail("invalid", "op must be one of %s", strings.Join(ops, ", "))
	}
	c, err := loadConfig()
	if err != nil {
		return nil, err
	}
	if q.Op == "config" {
		return c, nil
	}
	s, err := openStore()
	if err != nil {
		return nil, err
	}
	if q.Op == "status" {
		return map[string]any{"engine": s.alive(), "agent": c.Agent.Name, "via": c.Agent.Via, "actions": c.Actions.Allow, "can_confirm": allowed(c.Gates.Confirm)}, nil
	}
	if q.Op == "confirm" && !allowed(c.Gates.Confirm) && !allowed(c.Gates.LowRisk) {
		return nil, fail("forbidden", "%s may not confirm (gates.confirm_actors)", actor())
	}
	if q.Op != "confirm" && !allowed(c.Gates.Talk) {
		return nil, fail("forbidden", "%s may not talk to the assistant (gates.talk_actors)", actor())
	}
	if err := s.own(&c, q); err != nil {
		return nil, err
	}
	switch q.Op {
	case "say":
		return s.say(c, q)
	case "talks":
		return s.talks(&c)
	case "forget", "history":
		if !talkRe.MatchString(q.Conversation) {
			return nil, badTalk()
		}
		if q.Op == "history" {
			return s.history(&c, q.Conversation)
		}
		return s.forget(q.Conversation)
	case "turn":
		k, err := keyOf(q.Turn)
		if err != nil {
			return nil, err
		}
		t, err := s.load(k)
		if err != nil {
			return nil, err
		}
		t.settle()
		x := t.turn(q.Turn)
		if x == nil {
			return nil, fail("not_found", "there is no such turn")
		}
		return x.view(), nil
	case "confirm":
		return s.confirm(q, !allowed(c.Gates.Confirm))
	}
	return s.reject(q)
}

func badTalk() error { return fail("invalid", "conversation must be 1 to 80 of a-z, 0-9, :, _ and -") }

func (s Store) say(c Config, q request) (any, error) {
	if q.Locale == "" {
		q.Locale = "en"
	}
	text := strings.TrimSpace(printable(q.Text))
	switch {
	case !talkRe.MatchString(q.Conversation):
		return nil, badTalk()
	case languages[q.Locale] == "":
		return nil, fail("invalid", "locale must be pl or en")
	case text == "":
		return nil, fail("invalid", "the text is empty")
	case utf8.RuneCountInString(text) > maxChars || len(text) > maxBytes:
		return nil, fail("invalid", "the text is longer than %d characters or %d bytes", maxChars, maxBytes)
	case !s.alive():
		return nil, fail("unavailable", "%s", tr(q.Locale, "problem.engine"))
	}
	unlock, err := s.lock("lock", true)
	if err != nil {
		return nil, err
	}
	defer unlock()
	k := key(q.Conversation)
	t, err := s.load(k)
	if err != nil {
		if codeOf(err) != "not_found" {
			return nil, err
		}
		t = &Talk{Name: q.Conversation}
	}
	if t.settle(); t.pending() {
		return nil, fail("busy", "%s", tr(q.Locale, "problem.busy"))
	}
	x := &Turn{ID: newID("t", t.Name), Text: c.text(text, maxBytes), Locale: q.Locale, By: actor(), Remote: slices.Contains(c.Remote.Actors, actor()), State: turnPending, Actions: []*Action{}, Created: now(),
		Deadline: stamp(time.Now().Add(time.Duration(c.Agent.Timeout) * time.Second))}
	t.Turns, t.Updated = append(t.Turns, x), x.Created
	for len(t.Turns) > c.Keep.Turns {
		if slices.ContainsFunc(t.Turns[0].Actions, func(a *Action) bool { return a.State == actConfirmed || a.State == actRunning }) {
			break
		}
		t.Turns = t.Turns[1:]
	}
	if err := s.save(t); err != nil {
		return nil, err
	}
	if err := s.prune(c); err != nil {
		return nil, err
	}
	s.wake()
	emit(newEvent("asked", t.Name, "a sentence came in", map[string]any{"turn": x.ID, "bytes": len(x.Text)}))
	return map[string]any{"turn": x.ID, "conversation": t.Name, "state": x.State}, nil
}

func (s Store) talks(c *Config) (any, error) {
	type head struct {
		Conversation string `json:"conversation"`
		Updated      string `json:"updated_at"`
		Turns        int    `json:"turns"`
		Last         string `json:"last"`
		Pending      bool   `json:"pending"`
		Waiting      int    `json:"waiting"`
	}
	all, err := s.all()
	if err != nil {
		return nil, err
	}
	out := []head{}
	for _, t := range all {
		if !c.owns(t.Name) {
			continue
		}
		t.settle()
		h := head{Conversation: t.Name, Updated: t.Updated, Turns: len(t.Turns), Pending: t.pending()}
		for _, x := range t.Turns {
			if !c.asked(x) {
				continue
			}
			h.Last = clip(strings.Join(strings.Fields(x.Text), " "), 100)
			for _, a := range x.Actions {
				if a.State == actProposed {
					h.Waiting++
				}
			}
		}
		out = append(out, h)
	}
	return map[string]any{"talks": out, "engine": s.alive()}, nil
}

func (s Store) history(c *Config, name string) (any, error) {
	turns := []turnView{}
	t, err := s.load(key(name))
	if err != nil && codeOf(err) != "not_found" {
		return nil, err
	}
	if err == nil {
		t.settle()
		size := 0
		for i := len(t.Turns) - 1; i >= 0; i-- { // the latest that fit under the core's limit of 1 MiB
			x := t.Turns[i]
			if !c.asked(x) {
				continue
			}
			v := x.view()
			v.Text, v.By, v.Created = x.Text, x.By, x.Created
			if size += len(jsonOf(v)); size > 600<<10 {
				break
			}
			turns = append(turns, v)
		}
		slices.Reverse(turns)
	}
	return map[string]any{"conversation": name, "turns": turns}, nil
}

// forget deletes a conversation; the engine finds its file gone and cancels a job that still runs.
func (s Store) forget(name string) (any, error) {
	unlock, err := s.lock("lock", true)
	if err != nil {
		return nil, err
	}
	defer unlock()
	k := key(name)
	t, err := s.load(k)
	if codeOf(err) == "not_found" && err != nil {
		return map[string]any{"conversation": name, "forgotten": false}, nil
	}
	if err == nil && slices.ContainsFunc(t.Turns, func(x *Turn) bool {
		return slices.ContainsFunc(x.Actions, func(a *Action) bool { return a.State == actConfirmed || a.State == actRunning })
	}) {
		return nil, fail("busy", "an action of this conversation is being carried out")
	}
	if err := removeFile(s.path("talks", k+".json")); err != nil { // also one that cannot be read
		return nil, err
	}
	s.wake()
	emit(newEvent("forgotten", name, "a conversation was deleted", map[string]any{}))
	return map[string]any{"conversation": name, "forgotten": true}, nil
}

// decide changes one open proposal under the lock.
func (s Store) decide(id string, fn func(a *Action, l string) error) (k, name string, v actionView, err error) {
	if k, err = keyOf(id); err != nil {
		return
	}
	err = s.update(k, func(t *Talk) error {
		x, a := t.action(id)
		if a == nil {
			return fail("not_found", "there is no such action")
		}
		if a.expire(); a.State != actProposed {
			st := a.State
			if st == actConfirmed || st == actRunning {
				st = "confirmed"
			}
			return fail("conflict", "this action is %s already", st)
		}
		if err := fn(a, x.Locale); err != nil {
			return err
		}
		a.By, name, v = actor(), t.Name, a.view(x.Locale)
		return nil
	})
	return
}

func (s Store) reject(q request) (any, error) {
	_, name, v, err := s.decide(q.Action, func(a *Action, _ string) error { a.State = actRejected; return nil })
	if err != nil {
		return nil, err
	}
	emit(newEvent("rejected", name, v.Kind+": rejected", map[string]any{"action": v.ID, "kind": v.Kind, "by": actor()}))
	return map[string]any{"action": v}, nil
}

// confirm hands a proposal to the engine and waits for the deed. What the engine
// did not begin in time is taken back, so nothing happens long after the button.
// confirm with lowOnly is for an actor of gates.low_risk_actors.
func (s Store) confirm(q request, lowOnly bool) (any, error) {
	k, name, v, err := s.decide(q.Action, func(a *Action, l string) error {
		if lowOnly && a.Risk != riskLow {
			return fail("forbidden", "%s may confirm actions of low risk only (gates.low_risk_actors)", actor())
		}
		if subtle.ConstantTimeCompare([]byte(a.Digest), []byte(q.Digest)) != 1 || a.digest() != a.Digest {
			return fail("conflict", "the digest is not the one of this action: show it again")
		}
		if !s.alive() {
			return fail("unavailable", "%s", tr(l, "problem.engine"))
		}
		a.State = actConfirmed
		return nil
	})
	if err != nil {
		return nil, err
	}
	s.wake()
	emit(newEvent("confirmed", name, v.Kind+": confirmed", map[string]any{"action": v.ID, "kind": v.Kind, "by": actor(), "digest": v.Digest}))
	for began := time.Now(); time.Since(began) < confirmWait; time.Sleep(100 * time.Millisecond) {
		t, err := s.load(k)
		if err != nil {
			return nil, err
		}
		x, a := t.action(q.Action)
		if a == nil {
			return nil, fail("not_found", "there is no such action")
		}
		v = a.view(x.Locale)
		if a.State == actConfirmed && time.Since(began) > begunWait {
			err = s.update(k, func(t *Talk) error {
				if x, a := t.action(q.Action); a != nil && a.State == actConfirmed {
					a.State, a.Result = actFailed, tr(x.Locale, "result.notbegun")
				}
				return nil
			})
			if err != nil {
				return nil, err
			}
			continue
		}
		if a.State != actConfirmed && a.State != actRunning {
			break
		}
	}
	return map[string]any{"action": v}, nil
}

func document(op string, data any, err error) ([]byte, int) {
	doc := map[string]any{"ok": err == nil, "op": op}
	code := 0
	if err != nil {
		doc["error"] = map[string]string{"code": codeOf(err), "message": err.Error()}
		code = exitCodes[codeOf(err)]
	} else {
		doc["data"] = data
	}
	var b strings.Builder
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(doc)
	return []byte(b.String()), code
}

// API answers one JSON request with one JSON document.
func API(in io.Reader, out io.Writer) int {
	var q request
	raw, err := io.ReadAll(io.LimitReader(in, maxRequest))
	if err == nil && strict(raw, &q) != nil {
		err = fail("invalid", "the api entrypoint reads one JSON request on stdin with known fields, for example {\"op\":\"status\"}")
	}
	var data any
	if err == nil {
		data, err = handle(q)
	}
	doc, code := document(q.Op, data, err)
	_, _ = out.Write(doc)
	return code
}

const help = `assistant — talk to Kombinat; what changes something is only proposed until you confirm it

  say [--conversation NAME] [--locale pl|en] TEXT...
                         ask or tell something and wait for the answer (at most 24 seconds);
                         - as TEXT reads it from stdin
  turn TURN              an answer that was not ready yet
  confirm ACTION DIGEST  carry out a proposed action
  reject ACTION          turn it down
  talks                  the kept conversations
  history [NAME]         one conversation (default cli:main)
  forget [NAME]          delete it
  status | config        whether the engine runs, the settings

  --json before the command prints the api entrypoint's JSON document.
  Exit codes: 0 ok, 1 internal or a failed answer, 2 invalid, 3 not found (say and turn: no answer yet),
  4 conflict or busy, 5 config, 6 unavailable, 7 forbidden.
`

const cliTalk = "cli:main"

// CLI turns VERB ARGS into a request and prints its answer.
func CLI(args []string, in io.Reader, out, errOut io.Writer) int {
	began := time.Now()
	asJSON := len(args) > 0 && args[0] == "--json"
	if asJSON {
		args = args[1:]
	}
	if len(args) == 0 || args[0] == "help" || args[0] == "--help" || args[0] == "-h" {
		fmt.Fprint(out, help)
		return 0
	}
	q, err := parseArgs(args, in)
	var data any
	if err == nil {
		data, err = handle(q)
	}
	if m, ok := data.(map[string]any); ok && err == nil && q.Op == "say" {
		id, _ := m["turn"].(string)
		for {
			data, err = handle(request{Op: "turn", Turn: id})
			if v, ok := data.(turnView); err != nil || !ok || v.State != turnPending || time.Since(began) > 24*time.Second {
				break
			}
			time.Sleep(300 * time.Millisecond)
		}
	}
	doc, code := document(q.Op, data, err)
	v, isTurn := data.(turnView)
	if isTurn && err == nil {
		code = map[string]int{turnDone: 0, turnFailed: 1, turnPending: 3}[v.State]
	}
	switch {
	case asJSON:
		_, _ = out.Write(doc)
	case err != nil:
		fmt.Fprintln(errOut, "assistant:", err)
	case isTurn:
		printTurn(out, v)
	case q.Op == "config":
		raw, _ := json.Marshal(data)
		fmt.Fprintln(out, string(raw))
	default:
		raw, _ := json.MarshalIndent(data, "", "  ")
		fmt.Fprintln(out, string(raw))
	}
	return code
}

func parseArgs(args []string, in io.Reader) (request, error) {
	q := request{Op: args[0], Conversation: cliTalk}
	rest := args[1:]
	for q.Op == "say" && len(rest) > 1 && (rest[0] == "--conversation" || rest[0] == "--locale") {
		if rest[0] == "--locale" {
			q.Locale = rest[1]
		} else {
			q.Conversation = rest[1]
		}
		rest = rest[2:]
	}
	switch {
	case q.Op == "say" && len(rest) > 0 && !strings.HasPrefix(rest[0], "--"):
		if q.Text = strings.Join(rest, " "); q.Text == "-" {
			raw, err := io.ReadAll(io.LimitReader(in, maxRequest))
			q.Text = string(raw)
			return q, err
		}
	case q.Op == "turn" && len(rest) == 1:
		q.Turn = rest[0]
	case q.Op == "confirm" && len(rest) == 2:
		q.Action, q.Digest = rest[0], rest[1]
	case q.Op == "reject" && len(rest) == 1:
		q.Action = rest[0]
	case (q.Op == "history" || q.Op == "forget") && len(rest) == 1:
		q.Conversation = rest[0]
	case slices.Contains([]string{"history", "forget", "talks", "status", "config"}, q.Op) && len(rest) == 0:
	default:
		return q, fail("invalid", "wrong command or arguments; see help")
	}
	return q, nil
}

func printTurn(out io.Writer, v turnView) {
	switch v.State {
	case turnPending:
		fmt.Fprintf(out, "no answer yet; continue with: kombinat module run assistant -- turn %s\n", v.Turn)
	case turnDone:
		fmt.Fprintln(out, v.Answer)
	}
	for _, a := range v.Actions {
		fmt.Fprintf(out, "\n[%s, risk %s] %s\n%s\n", a.State, a.Risk, a.Title, a.Details)
		if a.Result != "" {
			fmt.Fprintln(out, a.Result)
		}
		if a.State == actProposed {
			fmt.Fprintf(out, "until %s: kombinat module run assistant -- confirm %s %s\n", a.Expires, a.ID, a.Digest)
		}
	}
	if v.Problem != "" {
		fmt.Fprintf(out, "\n! %s\n", v.Problem)
	}
}
