package vo

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

const (
	// startLimit is how long a program may take to load.
	startLimit = 90 * time.Second
	// maxOrder holds the longest recording as base64.
	maxOrder = maxRequest + 4096
)

func socket(name string) string { return filepath.Join(os.Getenv("KOMBINAT_DATA"), name) }

// order sends one order to a program of the worker and reads its answer.
func order(name string, o, doc any) error {
	conn, err := net.DialTimeout("unix", socket(name), 2*time.Second)
	if err != nil {
		return errors.New("its worker does not run")
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(27 * time.Second)) // the core ends a run after 30
	if err := json.NewEncoder(conn).Encode(o); err != nil {
		return errors.New("it does not listen")
	}
	if err := json.NewDecoder(io.LimitReader(conn, 2<<20)).Decode(doc); err != nil {
		return errors.New("no answer in time")
	}
	return nil
}

// warm lets a program load, or stay loaded. Nobody waits for it.
func warm(name string) {
	if conn, err := net.DialTimeout("unix", socket(name), time.Second); err == nil {
		_ = conn.SetDeadline(time.Now().Add(time.Second))
		_, _ = io.WriteString(conn, "null\n")
		conn.Close()
	}
}

// helper is a program that stays loaded while it is needed and gives the graphics card back afterwards. It answers
// one line for each line, and one when it is ready.
type helper struct {
	name, socket, program string
	args                  []string
	idle                  int // seconds
	log                   io.Writer

	l    net.Listener
	mu   sync.Mutex
	cmd  *exec.Cmd
	in   io.WriteCloser
	out  *bufio.Reader
	used time.Time
}

// serve answers orders on the socket, one after another.
func (h *helper) serve() error {
	_ = os.Remove(h.socket)
	l, err := net.Listen("unix", h.socket)
	if err != nil {
		return err
	}
	_ = os.Chmod(h.socket, 0o600)
	h.l = l
	go func() {
		for {
			conn, err := l.Accept()
			if err != nil {
				return
			}
			go func() {
				defer conn.Close()
				_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
				var o json.RawMessage
				if json.NewDecoder(io.LimitReader(conn, maxOrder)).Decode(&o) != nil {
					return
				}
				doc, err := h.do(o)
				if err != nil {
					doc, _ = json.Marshal(map[string]string{"error": err.Error()})
				}
				_, _ = conn.Write(append(doc, '\n'))
			}()
		}
	}()
	return nil
}

func (h *helper) close() {
	h.l.Close()
	if h.mu.TryLock() {
		h.stop()
	} // else it is in the middle of an order and ends with its closed input
}

// rest gives the card back when nobody asked for a while.
func (h *helper) rest() {
	if h.mu.TryLock() {
		if h.cmd != nil && time.Since(h.used) > time.Duration(h.idle)*time.Second {
			h.stop()
		}
		h.mu.Unlock()
	}
}

func (h *helper) stop() {
	if h.cmd == nil {
		return
	}
	_ = h.in.Close() // it ends when nobody can ask any more
	kill := time.AfterFunc(3*time.Second, func() { _ = h.cmd.Process.Kill() })
	_ = h.cmd.Wait()
	kill.Stop()
	h.cmd = nil
}

// line reads one answer of the program; a program that is too slow is killed.
func (h *helper) line(limit time.Duration) ([]byte, error) {
	cmd := h.cmd
	late := time.AfterFunc(limit, func() { _ = cmd.Process.Kill() })
	defer late.Stop()
	s, err := h.out.ReadBytes('\n')
	if err != nil {
		return nil, fmt.Errorf("it ended or took longer than %s (see the module's log)", limit)
	}
	return s, nil
}

func (h *helper) start() error {
	if h.cmd != nil {
		return nil
	}
	cmd := exec.Command(h.program, h.args...)
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(kv, "KOMBINAT_") {
			cmd.Env = append(cmd.Env, kv)
		}
	}
	cmd.Env = append(cmd.Env, "HF_HUB_OFFLINE=1", "TRANSFORMERS_OFFLINE=1")
	cmd.Stderr = h.log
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
	h.cmd, h.in, h.out = cmd, in, bufio.NewReaderSize(out, 1<<16)
	if _, err := h.line(startLimit); err != nil {
		h.stop()
		return err
	}
	return nil
}

// do passes one order on; null only loads the program.
func (h *helper) do(o json.RawMessage) (json.RawMessage, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	defer func() { h.used = time.Now() }()
	err := h.start()
	if err == nil && string(o) == "null" {
		return o, nil
	}
	if err == nil {
		_, err = h.in.Write(append(o, '\n'))
	}
	var raw []byte
	if err == nil {
		raw, err = h.line(25 * time.Second)
	}
	if err == nil && !json.Valid(raw) {
		err = errors.New("it answered something else than JSON")
	}
	if err != nil {
		h.stop()
		return nil, err
	}
	return raw, nil
}
