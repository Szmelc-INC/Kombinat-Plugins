package as

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"
)

// A live agent is one Claude Code in print mode that stays between the sentences of a conversation, so that an answer
// does not wait for the program to start and can be read while it is still being written.

const (
	driverClaude = "claude"
	// liveTurns is after how many messages a program is replaced: every sentence leaves an old state in its memory.
	liveTurns = 6
	// liveMax is how many programs stay at the same time.
	liveMax = 3
	// liveSilence is how long a program may say nothing at all before the worker is asked instead.
	liveSilence = 20 * time.Second
	liveLine    = 8 << 20
	// liveStep is the least time between two parts of an answer that are shown.
	liveStep = 500 * time.Millisecond
)

// errLive means that no live agent answered: the worker is asked then.
var errLive = errors.New("no live answer")

// lives are the programs that run, by conversation. A remote sentence has one of its own: what a local one brought
// into the program's memory must not get outside.
type lives struct {
	mu   sync.Mutex
	dir  string
	idle time.Duration
	m    map[string]*live
	log  func(format string, a ...any)
}

type live struct {
	key   string // of the conversation's file
	sig   string // what it was started with
	cmd   *exec.Cmd
	in    io.WriteCloser
	lines chan liveMsg
	dir   string
	asked int
	busy  bool
	used  time.Time
	kill  sync.Once
	over  chan struct{} // closed when the program is ended
}

type liveMsg struct {
	Type  string `json:"type"`
	Event struct {
		Type  string `json:"type"`
		Delta struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"delta"`
	} `json:"event"`
	Subtype string `json:"subtype"`
	IsError bool   `json:"is_error"`
	Result  string `json:"result"`
}

func newLives(s Store, idle time.Duration, log func(string, ...any)) *lives {
	l := &lives{dir: s.path("live"), idle: idle, m: map[string]*live{}, log: log}
	_ = os.RemoveAll(l.dir) // of an engine that was killed
	return l
}

// can says whether an agent of the fleet can be kept running: a Claude Code without any tools.
func (a agent) can() bool {
	return a.Driver == driverClaude && a.Access == "read" && a.Tier == "read"
}

// liveArgs is the command line, the fleet's own for access read, with streams instead of texts.
func liveArgs(a agent, model, effort string) ([]string, bool) {
	args := []string{"-p", "--strict-mcp-config", "--no-session-persistence", "--restricted", "--tools", "",
		"--input-format", "stream-json", "--output-format", "stream-json", "--include-partial-messages", "--verbose"}
	for _, o := range []struct {
		flag, want, own string
		list            []string
	}{{"--model", model, a.Model, a.Models}, {"--effort", effort, a.Effort, a.Efforts}} {
		v := o.want
		if v == "" {
			v = o.own
		} else if v != o.own && !slices.Contains(o.list, v) {
			return nil, false // the worker says it in words
		}
		if v != "" {
			args = append(args, o.flag, v)
		}
	}
	return args, true
}

// liveEnv is what the worker gives an agent. A variable the agent names and this module does not have may decide
// which account is used, so nothing is started without it.
func liveEnv(a agent, scratch string) ([]string, bool) {
	env := []string{"TMPDIR=" + scratch}
	for _, k := range append([]string{"PATH", "HOME", "LANG", "LC_ALL", "TZ"}, a.PassEnv...) {
		if strings.HasPrefix(k, "KOMBINAT_") {
			return nil, false
		}
		v, ok := os.LookupEnv(k)
		if ok {
			env = append(env, k+"="+v)
		} else if slices.Contains(a.PassEnv, k) {
			return nil, false
		}
	}
	return env, true
}

// take is the running program of a conversation, or a new one, marked busy until give.
func (l *lives) take(name string, remote bool, a agent, model, effort string) (*live, error) {
	id := name
	if remote {
		id += " remote"
	}
	args, ok := liveArgs(a, model, effort)
	if !ok {
		return nil, errLive
	}
	sig := a.Name + "\x00" + strings.Join(args, "\x00")
	l.mu.Lock()
	defer l.mu.Unlock()
	if p := l.m[id]; p != nil {
		if !p.busy && p.sig == sig && p.asked < liveTurns && !p.gone() {
			p.busy = true
			return p, nil
		}
		p.end()
		delete(l.m, id)
	}
	if len(l.m) >= liveMax { // the one that is silent for longest makes room
		old := ""
		for k, p := range l.m {
			if !p.busy && (old == "" || p.used.Before(l.m[old].used)) {
				old = k
			}
		}
		if old == "" {
			return nil, errLive
		}
		l.m[old].end()
		delete(l.m, old)
	}
	p, err := l.start(a, args)
	if err != nil {
		l.log("no live agent: %v", err) // of the operating system, never a text of the model
		return nil, errLive
	}
	p.key, p.sig, p.busy = key(name), sig, true
	l.m[id] = p
	return p, nil
}

func (l *lives) start(a agent, args []string) (*live, error) {
	if err := os.MkdirAll(l.dir, 0o700); err != nil {
		return nil, err
	}
	dir, err := os.MkdirTemp(l.dir, "p")
	if err != nil {
		return nil, err
	}
	env, ok := liveEnv(a, dir)
	if !ok {
		_ = os.RemoveAll(dir)
		return nil, errors.New("a variable of the agent's pass_env is missing here")
	}
	cmd := exec.Command("claude", args...)
	cmd.Dir, cmd.Env = dir, env
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	in, err := cmd.StdinPipe()
	var out io.ReadCloser
	if err == nil {
		out, err = cmd.StdoutPipe()
	}
	if err == nil {
		err = cmd.Start()
	}
	if err != nil {
		_ = os.RemoveAll(dir)
		return nil, err
	}
	p := &live{cmd: cmd, in: in, dir: dir, used: time.Now(), lines: make(chan liveMsg, 64), over: make(chan struct{})}
	go func() {
		sc := bufio.NewScanner(out)
		sc.Buffer(make([]byte, 64<<10), liveLine)
		for sc.Scan() {
			var m liveMsg
			if json.Unmarshal(sc.Bytes(), &m) != nil || (m.Type != "stream_event" && m.Type != "result") {
				continue
			}
			select {
			case p.lines <- m:
			case <-p.over:
			}
		}
		close(p.lines)
		p.end()
	}()
	return p, nil
}

func (p *live) gone() bool {
	select {
	case <-p.over:
		return true
	default:
		return false
	}
}

// end stops the program with everything it started and removes its empty directory.
func (p *live) end() {
	p.kill.Do(func() {
		close(p.over)
		_ = syscall.Kill(-p.cmd.Process.Pid, syscall.SIGKILL)
		go func() {
			_ = p.cmd.Wait()
			_ = os.RemoveAll(p.dir)
		}()
	})
}

// give returns a program after its answer; one that failed is not kept.
func (l *lives) give(p *live, ok bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if p.busy, p.used = false, time.Now(); !ok {
		p.end()
	}
}

// sweep ends what nobody spoke to for a while, what broke, and what belongs to a conversation that is gone.
func (l *lives) sweep(kept func(key string) bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for id, p := range l.m {
		if !p.busy && (p.gone() || time.Since(p.used) > l.idle) || kept != nil && !kept(p.key) {
			p.end()
			delete(l.m, id)
		}
	}
}

// stop ends all of them.
func (l *lives) stop() {
	l.mu.Lock()
	defer l.mu.Unlock()
	for id, p := range l.m {
		p.end()
		delete(l.m, id)
	}
	_ = os.RemoveAll(l.dir)
}

// ask sends one message and reads the reply; seen gets what stands there of answer and speech while it grows.
func (p *live) ask(ctx context.Context, text string, seen func(answer string, whole bool, speech string)) (string, error) {
	raw, err := json.Marshal(map[string]any{"type": "user", "message": map[string]string{"role": "user", "content": text}})
	if err != nil {
		return "", errLive
	}
	p.asked++
	sent := make(chan error, 1)
	go func() { _, err := p.in.Write(append(raw, '\n')); sent <- err }() // a program that does not read must not hold this up
	silence := time.NewTimer(liveSilence)
	defer silence.Stop()
	var said strings.Builder
	for {
		select {
		case <-ctx.Done():
			return "", errLive
		case <-silence.C:
			return "", errLive
		case err := <-sent:
			if err != nil {
				return "", errLive
			}
			sent = nil
		case m, ok := <-p.lines:
			if !ok {
				return "", errLive
			}
			silence.Reset(liveSilence)
			if m.Type == "result" {
				// A usage limit comes this way too. The worker then hits it as well, says when it ends and tells the fleet.
				if m.IsError || m.Subtype != "success" || strings.TrimSpace(m.Result) == "" {
					return "", errLive
				}
				return m.Result, nil
			}
			switch {
			case m.Event.Type == "message_start":
				said.Reset()
			case m.Event.Type == "content_block_delta" && m.Event.Delta.Type == "text_delta":
				said.WriteString(m.Event.Delta.Text)
				if answer, whole, speech := written(said.String()); answer != "" {
					seen(answer, whole, speech)
				}
			}
		}
	}
}

// written reads the strings "answer" and "speech" at the beginning of a reply that is still being written: the answer
// as far as it goes, the speech only when it is complete. A reply that begins with anything else is waited for.
func written(s string) (answer string, whole bool, speech string) {
	i := strings.IndexByte(s, '{')
	if i < 0 {
		return
	}
	s = s[i+1:]
	for {
		name, done, rest := literal(s)
		rest, colon := strings.CutPrefix(strings.TrimLeft(rest, blank), ":")
		if !done || !colon || name != "answer" && name != "speech" {
			return
		}
		text, done, rest := literal(rest)
		if name == "answer" {
			answer, whole = text, done
		} else if done {
			speech = text
		}
		rest, comma := strings.CutPrefix(strings.TrimLeft(rest, blank), ",")
		if !done || !comma {
			return
		}
		s = rest
	}
}

const blank = " \t\r\n"

// literal decodes the JSON string s begins with, also one without its end; rest is what follows it.
func literal(s string) (text string, done bool, rest string) {
	s = strings.TrimLeft(s, blank)
	if s == "" || s[0] != '"' {
		return
	}
	good := 1 // up to here nothing is cut in the middle
	for i := 1; i < len(s); {
		switch s[i] {
		case '"':
			done = json.Unmarshal([]byte(s[:i+1]), &text) == nil
			return text, done, s[i+1:]
		case '\\':
			n := 2
			if i+1 < len(s) && s[i+1] == 'u' {
				n = 6
			}
			i += n
		default:
			i++
		}
		if i <= len(s) {
			good = i
		}
	}
	_ = json.Unmarshal([]byte(s[:good]+`"`), &text)
	return text, false, ""
}

// shown is how much of an unfinished answer can be read already: up to the end of a sentence or a line, cleaned like
// the finished one, so that it is a beginning of that. Half a secret has no shape, so nothing ends inside quotes, and
// with patterns of the human only whole lines are shown.
func (c *Config) shown(part string, whole bool) string {
	if whole {
		return c.text(part, maxAnswer)
	}
	s := strings.TrimLeft(c.mask(printable(part)), blank)
	for i := len(s) - 1; i > 0; i-- {
		if s[i] != '\n' && (s[i] != ' ' || len(c.masks) > 0 || !sentenceEnd(s[:i])) {
			continue
		}
		if out := strings.TrimSpace(s[:i]); len(out) <= maxAnswer {
			return out
		}
	}
	return ""
}

// shortened are words with a full stop that ends no sentence.
var shortened = []string{"np", "tzn", "tj", "m.in", "nr", "ok", "ul", "godz", "e.g", "i.e", "no"}

func sentenceEnd(s string) bool {
	word := s[strings.LastIndexAny(s, " \n")+1:]
	line := s[strings.LastIndexByte(s, '\n')+1:]
	if strings.Count(line, `"`)%2 != 0 || openRe.MatchString(line) {
		return false
	}
	end := strings.TrimRight(word, `*_)"”`)
	stem := strings.TrimRight(end, ".!?…")
	if stem == end {
		return false
	}
	return strings.HasSuffix(end, "!") || strings.HasSuffix(end, "?") ||
		strings.Trim(stem, "0123456789") != "" && !slices.Contains(shortened, strings.ToLower(strings.TrimLeft(stem, "(")))
}
