package vo

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"
	"time"
)

const (
	maxRequest = 1 << 20
	maxText    = 4000 // characters, the assistant's limit
	maxTitle   = 160  // bytes of a task's title
	// conversation is this module's one name at the assistant.
	conversation = "voice:main"
	// maxWait is how long turn may wait for an answer, in seconds, clear of the core's 30.
	maxWait = 20
)

// request is one call; every op uses the fields it names in MODULE.md.
type request struct {
	Op     string          `json:"op"`
	Audio  []byte          `json:"audio"` // base64 in JSON
	Text   string          `json:"text"`
	Locale string          `json:"locale"`
	Turn   json.RawMessage `json:"turn"`
	Wait   int             `json:"wait"`
	Known  int             `json:"known"`
	Wake   string          `json:"wake"`
	Action string          `json:"action"`
}

// turn is what this module reads of the assistant's answer. Digests stay in
// here: check drops them before anything is answered.
type turn struct {
	Turn    json.RawMessage `json:"turn"`
	State   string          `json:"state"`
	Answer  string          `json:"answer"`
	Speech  string          `json:"speech"`
	Problem string          `json:"problem"`
	Size    int             `json:"size"` // bytes of answer and speech, for the next look
	Actions []struct {
		ID      string `json:"id"`
		Title   string `json:"title"`
		Details string `json:"details"`
		Risk    string `json:"risk"`
		State   string `json:"state"`
		Result  string `json:"result"`
		Digest  string `json:"digest,omitempty"`
	} `json:"actions"`
}

func (t turn) check(assistant string) (turn, error) {
	if len(t.Turn) == 0 || len(t.Turn) > 200 || (t.State != "pending" && t.State != "done" && t.State != "failed") {
		return t, fail("internal", "%s: its answer does not follow the contract", assistant)
	}
	t.Answer, t.Speech, t.Problem = plain(t.Answer), plain(t.Speech), clean(t.Problem, 500)
	t.Size = len(t.Answer) + len(t.Speech)
	for i := range t.Actions {
		a := &t.Actions[i]
		a.ID, a.Title, a.Details, a.Result, a.Digest = clean(a.ID, 200), clean(a.Title, 300), plain(a.Details), plain(a.Result), ""
	}
	return t, nil
}

// handle answers one request.
func handle(q request) (any, error) {
	c, err := loadConfig()
	if err != nil {
		return nil, err
	}
	switch q.Op {
	case "status":
		return c.status(), nil
	case "config":
		return c, nil
	}
	if err := c.human(); err != nil {
		return nil, err
	}
	switch q.Op {
	case "hear":
		return c.hear(q.Audio, q.Wake)
	case "wake":
		return map[string]any{"engine": c.Recognition.Engine}, c.wake()
	case "say":
		return c.say(q.Text, q.Locale)
	case "turn":
		t, err := c.await(q.Turn, q.Wait, q.Known)
		if err != nil {
			return nil, err
		}
		return t.check(c.Modules.Assistant)
	case "speak":
		return c.speak(q.Text)
	case "do":
		return c.do(q)
	case "task":
		return c.task(q.Text)
	case "forget":
		var none any
		return map[string]any{}, ask(c.Modules.Assistant, map[string]any{"op": "forget", "conversation": conversation}, &none)
	}
	return nil, fail("invalid", "op must be status, config, hear, wake, say, turn, speak, do, task or forget")
}

func (c Config) look(id json.RawMessage) (t turn, err error) {
	if len(id) == 0 || len(id) > 200 || strings.ContainsAny(string(id[:1]), "{[n") {
		return t, fail("invalid", "turn must be the id that say answered")
	}
	return t, ask(c.Modules.Assistant, map[string]any{"op": "turn", "turn": id}, &t)
}

// await looks at a turn and, while it is pending, for up to wait seconds more. The log says when the assistant
// wrote something, and a part of the answer the caller does not know yet (known: its size) ends the wait; without the grant events.read the assistant is asked again and again.
func (c Config) await(id json.RawMessage, wait, known int) (turn, error) {
	if wait < 0 || wait > maxWait {
		return turn{}, fail("invalid", "wait must be 0 to %d seconds", maxWait)
	}
	end := time.Now().Add(time.Duration(wait) * time.Second)
	var after int64
	var deaf error
	if wait > 0 {
		after, deaf = news(0, 0) // before the look, so that nothing falls between the two
	}
	for {
		t, err := c.look(id)
		if err != nil || t.State != "pending" {
			return t, err
		}
		if n := len(plain(t.Answer)) + len(plain(t.Speech)); n != known && n > 0 { // the assistant wrote a part of it
			return t, nil
		}
		for seen := after; after == seen; {
			left := time.Until(end)
			if left < time.Second {
				return t, nil
			}
			if deaf == nil {
				after, deaf = news(after, min(left, 15*time.Second))
			}
			if deaf != nil {
				time.Sleep(min(left, 1500*time.Millisecond))
				break
			}
		}
	}
}

// do carries out an action of low risk that the assistant proposed for a sentence
// said here. The assistant checks risk and actor again.
func (c Config) do(q request) (any, error) {
	if !c.Talk.DoAtOnce {
		return nil, fail("forbidden", "nothing is done without a click (talk.do_at_once)")
	}
	t, err := c.look(q.Turn)
	if err != nil {
		return nil, err
	}
	for _, a := range t.Actions {
		if a.ID != q.Action || q.Action == "" {
			continue
		}
		if a.Risk != "low" || a.State != "proposed" {
			return nil, fail("forbidden", "only an open action of low risk is done without a click")
		}
		var got struct {
			Action struct {
				State  string `json:"state"`
				Result string `json:"result"`
			} `json:"action"`
		}
		if err := ask(c.Modules.Assistant, map[string]any{"op": "confirm", "action": a.ID, "digest": a.Digest}, &got); err != nil {
			return nil, err
		}
		emit("did", "voice", "an action of low risk was carried out", map[string]any{"turn": t.Turn, "action": clean(a.ID, 200)})
		return map[string]string{"state": clean(got.Action.State, 40), "result": plain(got.Action.Result)}, nil
	}
	return nil, fail("not_found", "there is no such action")
}

func (c Config) status() map[string]any {
	near := reach(c.Modules.Assistant, c.Modules.Tasks)
	return map[string]any{
		"ready": c.missing() == "", "missing": c.missing(),
		"finds_speech": c.finder(),
		"engine":       c.Recognition.Engine, "python": c.Recognition.Python, "card_model": c.Recognition.CardModel,
		"program": c.Recognition.Program, "model": c.Recognition.Model, "language": c.Recognition.Language,
		"assistant": map[string]string{"name": c.Modules.Assistant, "state": near[c.Modules.Assistant], "conversation": conversation},
		"tasks":     map[string]string{"name": c.Modules.Tasks, "state": near[c.Modules.Tasks]},
		"record":    c.Record, "talk": c.Talk, "listen": c.Listen, "speaker": c.Speaker.Engine, "notices": c.Notices,
	}
}

func sentence(text string) (string, error) {
	text = strings.TrimSpace(plain(text))
	if text == "" {
		return "", fail("invalid", "the text is empty")
	}
	if n := len([]rune(text)); n > maxText {
		return "", fail("invalid", "the text has %d characters, more than %d", n, maxText)
	}
	return text, nil
}

func (c Config) say(text, locale string) (any, error) {
	text, err := sentence(text)
	if err != nil {
		return nil, err
	}
	if c.Recognition.Language != "auto" { // who speaks Polish wants a Polish answer
		locale = c.Recognition.Language
	}
	if locale != "pl" {
		locale = "en"
	}
	var t turn
	if err := ask(c.Modules.Assistant, map[string]any{"op": "say", "conversation": conversation, "text": text, "locale": locale}, &t); err != nil {
		return nil, err
	}
	if t, err = t.check(c.Modules.Assistant); err != nil {
		return nil, err
	}
	c.warm()
	emit("said", "voice", "a sentence went to "+c.Modules.Assistant, map[string]any{"turn": t.Turn, "characters": len([]rune(text))})
	return t, nil
}

// task saves the text as a new task: its first line is the title, and a text
// that does not fit there is kept whole as the task's prompt.
func (c Config) task(text string) (any, error) {
	text, err := sentence(text)
	if err != nil {
		return nil, err
	}
	title := titleOf(text)
	add := map[string]any{"op": "add", "title": title}
	if title != text {
		add["body"] = map[string]string{"prompt": text}
	}
	var got struct {
		Task struct {
			ID    int64  `json:"id"`
			Title string `json:"title"`
		} `json:"task"`
	}
	if err := ask(c.Modules.Tasks, add, &got); err != nil {
		return nil, err
	}
	emit("task", fmt.Sprintf("task/%d", got.Task.ID), "a dictated task was saved", map[string]any{"task": got.Task.ID})
	return got, nil
}

func titleOf(text string) string {
	first, _, _ := strings.Cut(text, "\n")
	first = strings.Join(strings.Fields(first), " ")
	if len(first) <= maxTitle {
		return first
	}
	cut := maxTitle - len("…")
	for cut > 0 && first[cut]&0xC0 == 0x80 { // not inside a character
		cut--
	}
	if i := strings.LastIndexByte(first[:cut], ' '); i > cut/2 {
		cut = i
	}
	return first[:cut] + "…"
}

func document(op string, data any, err error) (string, int) {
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
	return b.String(), code
}

// API answers one JSON request with one JSON document.
func API(in io.Reader, out io.Writer) int {
	var q request
	raw, err := io.ReadAll(io.LimitReader(in, maxRequest+1))
	if err == nil && (len(raw) > maxRequest || json.Unmarshal(raw, &q) != nil) {
		err = fail("invalid", "the api entrypoint reads one JSON request of at most 1 MiB on stdin, for example {\"op\":\"status\"}")
	}
	var data any
	if err == nil {
		data, err = handle(q)
	}
	doc, code := document(clean(q.Op, 40), data, err)
	_, _ = io.WriteString(out, doc)
	return code
}

const help = `voice — speech to text on this computer, then to the assistant or into a task

  status                        what is ready and what is missing (exit 3: speech is not recognised yet)
  hear /ABSOLUTE/FILE.wav       print the text of a recording: PCM 16 bit, mono, 16000 Hz (exit 3: nothing heard)
  task TEXT...                  save a text as a task, as the page's button does
  config                        the merged config as JSON

  --json before the command prints the api entrypoint's JSON document.
  Talking happens on the module's page in the web panel.
  Errors: 1 internal, 2 invalid, 4 not found, 5 config, 7 forbidden.
`

// CLI turns VERB ARGS into a request and prints its answer.
func CLI(args []string, out, errOut io.Writer) int {
	asJSON := len(args) > 0 && args[0] == "--json"
	if asJSON {
		args = args[1:]
	}
	if len(args) == 0 || args[0] == "help" || args[0] == "--help" || args[0] == "-h" {
		fmt.Fprint(out, help)
		return 0
	}
	q := request{Op: args[0]}
	var data any
	var err error
	switch {
	case (q.Op == "status" || q.Op == "config") && len(args) == 1:
	case q.Op == "hear" && len(args) == 2:
		q.Audio, err = readWAV(args[1])
	case q.Op == "task" && len(args) > 1:
		q.Text = strings.Join(args[1:], " ")
	default:
		err = fail("invalid", "unknown command or wrong arguments; see: kombinat module run voice -- help")
	}
	if err == nil {
		data, err = handle(q)
	}
	doc, code := document(q.Op, data, err)
	switch d := data.(type) {
	case map[string]any:
		if err == nil && d["ready"] == false {
			code = 3
		}
	case heard:
		if err == nil && d.Silent {
			code = 3
		}
	}
	if asJSON {
		fmt.Fprint(out, doc)
		return code
	}
	if err != nil {
		fmt.Fprintln(errOut, "voice:", err)
		return code
	}
	switch d := data.(type) {
	case heard:
		if d.Silent {
			fmt.Fprintln(errOut, "voice: nothing heard")
		} else {
			fmt.Fprintln(out, d.Text)
		}
	case Config:
		_ = json.NewEncoder(out).Encode(d)
	case map[string]any:
		printStatus(out, d)
	default:
		fmt.Fprintln(out, "saved as a task")
	}
	return code
}

func printStatus(out io.Writer, d map[string]any) {
	speech := "ready"
	if d["missing"] != "" {
		speech = fmt.Sprintf("the %v is missing at %v (Setup in MODULE.md)", d["missing"], d[d["missing"].(string)])
	}
	fmt.Fprintf(out, "recognition: %s\n", speech)
	if d["finds_speech"] == false {
		fmt.Fprintln(out, "noise: may become words, the file recognition.speech_model is missing (Setup in MODULE.md)")
	}
	words := map[string]string{"ok": "ready", "off": "not running", "grant": "out of reach: the human must grant voice:modules.call"}
	for _, k := range []string{"assistant", "tasks"} {
		m := d[k].(map[string]string)
		fmt.Fprintf(out, "%s: %s\n", m["name"], words[m["state"]])
	}
}

// readWAV reads a recording named on the command line; a little more than fits
// is enough to say that it is too long.
func readWAV(name string) ([]byte, error) {
	f, err := os.Open(name)
	if err != nil {
		return nil, fail("not_found", "%v", err)
	}
	defer f.Close()
	if info, err := f.Stat(); err != nil || !info.Mode().IsRegular() || info.Size() > (maxSeconds+2)*bytesPerSec {
		return nil, fail("invalid", "%s is not a file, or longer than %d s", name, maxSeconds)
	}
	return io.ReadAll(f)
}
