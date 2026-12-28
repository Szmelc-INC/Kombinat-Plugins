package vo

import (
	"bufio"
	"context"
	_ "embed"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"
)

const (
	engineBrowser = "browser"
	engineReverb  = "reverb"
	// maxSpoken is a piece of an answer: its sound must fit into the 1 MiB one run may answer.
	maxSpoken = 240
	maxSound  = 740 << 10
	// startLimit is how long the voice may take to load.
	startLimit = 90 * time.Second
)

//go:embed reverb.py
var reverbPy string

// sound is what the voice made of a piece of text: 16 bit samples, mono, as base64.
type sound struct {
	Rate int    `json:"rate"`
	PCM  string `json:"pcm"`
}

type order struct {
	Text  string  `json:"text"` // "" only loads the voice
	Speed float64 `json:"speed"`
}

type spokenDoc struct {
	sound
	Error string `json:"error,omitempty"`
}

func socket() string { return filepath.Join(os.Getenv("KOMBINAT_DATA"), "speaker.sock") }

// speak asks the worker for the sound of a piece of an answer.
func (c Config) speak(text string) (any, error) {
	if c.Speaker.Engine == engineBrowser {
		return nil, fail("config", "speaker.engine is browser: the page speaks by itself")
	}
	text = clean(text, maxText)
	if n := len([]rune(text)); n == 0 || n > maxSpoken {
		return nil, fail("invalid", "a piece to speak needs 1 to %d characters", maxSpoken)
	}
	conn, err := net.DialTimeout("unix", socket(), 2*time.Second)
	if err != nil {
		return nil, fail("internal", "the voice's worker does not run")
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(27 * time.Second)) // the core ends a run after 30
	if err := json.NewEncoder(conn).Encode(order{text, c.Talk.Rate}); err != nil {
		return nil, fail("internal", "the voice does not listen")
	}
	var got spokenDoc
	if err := json.NewDecoder(io.LimitReader(conn, 2<<20)).Decode(&got); err != nil {
		return nil, fail("internal", "the voice gave no answer in time")
	}
	if got.Error != "" {
		return nil, fail("internal", "the voice failed: %s", clean(got.Error, 300))
	}
	if raw, err := base64.StdEncoding.DecodeString(got.PCM); err != nil || len(raw) == 0 || len(raw) > maxSound || got.Rate < 8000 || got.Rate > 48000 {
		return nil, fail("internal", "the voice gave an unusable sound")
	}
	return got.sound, nil
}

// warm lets the voice load while the assistant still thinks. Nobody waits for it.
func (c Config) warm() {
	if c.Speaker.Engine == engineBrowser {
		return
	}
	if conn, err := net.DialTimeout("unix", socket(), time.Second); err == nil {
		_ = conn.SetDeadline(time.Now().Add(time.Second))
		_ = json.NewEncoder(conn).Encode(order{})
		conn.Close()
	}
}

// mouth is the program that speaks: it stays loaded while it is needed and gives the graphics card back afterwards.
type mouth struct {
	c    Config
	mu   sync.Mutex
	cmd  *exec.Cmd
	in   io.WriteCloser
	out  *bufio.Reader
	used time.Time
	log  io.Writer
}

func (m *mouth) stop() {
	if m.cmd == nil {
		return
	}
	_ = m.in.Close() // it ends when nobody can ask any more
	kill := time.AfterFunc(3*time.Second, func() { _ = m.cmd.Process.Kill() })
	_ = m.cmd.Wait()
	kill.Stop()
	m.cmd = nil
}

// line reads one answer of the program; a program that is too slow is killed.
func (m *mouth) line(limit time.Duration) (string, error) {
	cmd := m.cmd
	late := time.AfterFunc(limit, func() { _ = cmd.Process.Kill() })
	defer late.Stop()
	s, err := m.out.ReadString('\n')
	if err != nil {
		return "", fmt.Errorf("it ended or took longer than %s (see the module's log)", limit)
	}
	return s, nil
}

func (m *mouth) start() error {
	if m.cmd != nil {
		return nil
	}
	s := m.c.Speaker
	cmd := exec.Command(home(s.Python), "-I", "-c", reverbPy, home(s.Model), s.Voice, m.c.tongue())
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(kv, "KOMBINAT_") {
			cmd.Env = append(cmd.Env, kv)
		}
	}
	cmd.Env = append(cmd.Env, "HF_HUB_OFFLINE=1", "TRANSFORMERS_OFFLINE=1")
	cmd.Stderr = m.log
	in, err := cmd.StdinPipe()
	if err != nil {
		return err
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	m.cmd, m.in, m.out = cmd, in, bufio.NewReaderSize(out, 1<<16)
	if _, err := m.line(startLimit); err != nil {
		m.stop()
		return err
	}
	return nil
}

func (m *mouth) say(o order) (doc spokenDoc) {
	m.mu.Lock()
	defer m.mu.Unlock()
	defer func() { m.used = time.Now() }()
	err := m.start()
	if err == nil && o.Text == "" {
		return doc
	}
	var raw string
	if err == nil {
		err = json.NewEncoder(m.in).Encode(o)
	}
	if err == nil {
		raw, err = m.line(25 * time.Second)
	}
	if err == nil {
		err = json.Unmarshal([]byte(raw), &doc)
	}
	if err != nil {
		m.stop()
		return spokenDoc{Error: err.Error()}
	}
	return doc
}

// Speaker is the worker entrypoint: it answers speak on a socket in the module's data directory.
func Speaker(out, errOut io.Writer) int {
	c, err := loadConfig()
	if err != nil {
		fmt.Fprintln(errOut, "voice:", err)
		return exitCodes[codeOf(err)]
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()
	core := os.Getppid()
	if c.Speaker.Engine == engineBrowser { // nothing to do, but a worker that ends is started again
		for ctx.Err() == nil && os.Getppid() == core {
			pause(ctx, time.Second)
		}
		return 0
	}
	_ = os.Remove(socket())
	l, err := net.Listen("unix", socket())
	if err != nil {
		fmt.Fprintln(errOut, "voice:", err)
		return 1
	}
	defer l.Close()
	_ = os.Chmod(socket(), 0o600)
	m := &mouth{c: c, log: errOut}
	go func() {
		for {
			conn, err := l.Accept()
			if err != nil {
				return
			}
			go func() {
				defer conn.Close()
				_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
				var o order
				if json.NewDecoder(io.LimitReader(conn, 1<<16)).Decode(&o) != nil {
					return
				}
				_ = json.NewEncoder(conn).Encode(m.say(o))
			}()
		}
	}()
	fmt.Fprintln(out, "voice: ready to speak")
	for ctx.Err() == nil && os.Getppid() == core {
		pause(ctx, time.Second)
		if m.mu.TryLock() {
			if m.cmd != nil && time.Since(m.used) > time.Duration(c.Speaker.IdleSeconds)*time.Second {
				m.stop()
			}
			m.mu.Unlock()
		}
	}
	l.Close()
	if m.mu.TryLock() {
		m.stop()
	} // else it is in the middle of a sentence and ends with its closed input
	return 0
}

func pause(ctx context.Context, d time.Duration) {
	select {
	case <-ctx.Done():
	case <-time.After(d):
	}
}
