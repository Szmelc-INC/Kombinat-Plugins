package wk

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

func sha(s string) string {
	h := sha256.Sum256([]byte(s))
	return hex.EncodeToString(h[:])
}

func firstLine(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = s[:i]
	}
	return cleanLine(s, 300)
}

// capped keeps the first max bytes written and counts the rest.
type capped struct {
	max   int
	buf   []byte
	extra bool
}

func (c *capped) Write(p []byte) (int, error) {
	if room := c.max - len(c.buf); room > 0 {
		if len(p) > room {
			c.buf, c.extra = append(c.buf, p[:room]...), true
		} else {
			c.buf = append(c.buf, p...)
		}
	} else if len(p) > 0 {
		c.extra = true
	}
	return len(p), nil
}

// tail keeps the last max bytes written.
type tail struct {
	max int
	buf []byte
}

func (t *tail) Write(p []byte) (int, error) {
	t.buf = append(t.buf, p...)
	if len(t.buf) > t.max {
		t.buf = t.buf[len(t.buf)-t.max:]
	}
	return len(p), nil
}

// running is one adapter this worker started.
type running struct {
	id      int64
	pgid    int
	stopped chan struct{}
	mu      sync.Mutex
	why     string // why this worker stopped it (cancel, timeout, shutdown)
}

func (r *running) stop(why string) {
	r.mu.Lock()
	if r.why == "" {
		r.why = why
	}
	r.mu.Unlock()
	_ = syscall.Kill(-r.pgid, syscall.SIGTERM)
	go func() {
		select {
		case <-r.stopped:
		case <-time.After(5 * time.Second):
			_ = syscall.Kill(-r.pgid, syscall.SIGKILL)
		}
	}()
}

func (r *running) reason() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.why
}

// adapterEnv is the minimal environment of an adapter: no core secrets,
// no tokens, only what the agent's pass_env names.
func adapterEnv(a Agent, workdir, scratch string, id int64) []string {
	env := []string{"KOMBINAT_JOB=" + strconv.FormatInt(id, 10), "KOMBINAT_WORKDIR=" + workdir, "TMPDIR=" + scratch}
	for _, k := range append([]string{"PATH", "HOME", "LANG", "LC_ALL", "TZ"}, a.PassEnv...) {
		if v, ok := os.LookupEnv(k); ok {
			env = append(env, k+"="+v)
		}
	}
	return env
}

// start runs one adapter in its own process group, in an empty work
// directory or the job's chosen one; done receives its result. Only the
// scratch directory under KOMBINAT_DATA/work is ever created or removed:
// a chosen directory is the human's and stays as the agent left it.
func (w *Worker) start(c *claimed, done chan<- finished) (*running, error) {
	scratch := w.Store.path("work", "job-"+strconv.FormatInt(c.job.ID, 10))
	_ = os.RemoveAll(scratch)
	if err := os.MkdirAll(scratch, 0o700); err != nil {
		return nil, err
	}
	workdir := scratch
	if c.job.Dir != "" {
		workdir = c.job.Dir
	}
	cmd := exec.Command(c.agent.Command[0], c.agent.Command[1:]...)
	cmd.Dir, cmd.Env = workdir, adapterEnv(c.agent, workdir, scratch, c.job.ID)
	cmd.Stdin = strings.NewReader(c.prompt)
	out := &capped{max: w.Cfg.Run.OutputMaxBytes}
	errTail := &tail{max: 2000}
	cmd.Stdout, cmd.Stderr = out, errTail
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	began := time.Now()
	if err := cmd.Start(); err != nil {
		os.RemoveAll(scratch)
		return nil, err
	}
	r := &running{id: c.job.ID, pgid: cmd.Process.Pid, stopped: make(chan struct{})}
	limit := time.Duration(c.agent.TimeoutSeconds) * time.Second
	timer := time.AfterFunc(limit, func() { r.stop(fmt.Sprintf("time limit exceeded (%d s)", c.agent.TimeoutSeconds)) })
	go func() {
		err := cmd.Wait()
		timer.Stop()
		close(r.stopped)
		_ = syscall.Kill(-r.pgid, syscall.SIGKILL) // leftovers of the group
		res := result{wall: time.Since(began), output: strings.TrimSpace(string(out.buf)), truncated: out.extra, stderr: termText(string(errTail.buf))}
		code := cmd.ProcessState.ExitCode()
		if ws, ok := cmd.ProcessState.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
			code = 128 + int(ws.Signal())
		}
		res.exit = &code
		why := r.reason()
		var ee *exec.ExitError
		switch {
		case strings.HasPrefix(why, "cancel"):
			res.cancelled = strings.TrimPrefix(why, "cancel: ")
		case why != "":
			res.err = why
		case err != nil && !errors.As(err, &ee):
			res.err = "adapter: " + err.Error()
		case code != 0:
			res.err = fmt.Sprintf("the adapter exited with code %d", code)
			if l := lastLine(res.stderr); l != "" {
				res.err += ": " + w.Cfg.Scrub(l)
			}
		case res.output == "":
			res.err = "the agent returned no answer"
		}
		os.RemoveAll(scratch)
		done <- finished{id: c.job.ID, res: res}
	}()
	return r, nil
}

// termCtl matches terminal escape sequences: CSI (cursor, erase, colour)
// and OSC (titles), which progress spinners write even off a terminal.
var termCtl = regexp.MustCompile(`\x1b\[[0-9;?]*[ -/]*[@-~]|\x1b\][^\x07\x1b]*(\x07|\x1b\\)|\x1b[@-Z\\-_]`)

// termText turns what a program wrote for a terminal into plain lines:
// a carriage return or an erase-line overwrites what came before on its
// line, escapes go, and lines of only spinner frames are dropped.
func termText(s string) string {
	s = strings.NewReplacer("\x1b[2K", "\r", "\x1b[1G", "\r", "\x1b[0G", "\r").Replace(s)
	s = termCtl.ReplaceAllString(s, "")
	var out []string
	for _, line := range strings.Split(s, "\n") {
		if i := strings.LastIndexByte(strings.TrimRight(line, "\r"), '\r'); i >= 0 {
			line = line[i+1:]
		}
		line = strings.TrimRight(line, "\r \t")
		if strings.TrimFunc(line, func(r rune) bool { return r == ' ' || (r >= 0x2800 && r <= 0x28ff) }) == "" {
			continue
		}
		out = append(out, line)
	}
	return strings.TrimSpace(strings.Join(out, "\n"))
}

func lastLine(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.LastIndexByte(s, '\n'); i >= 0 {
		s = s[i+1:]
	}
	return cleanLine(s, 300)
}

type finished struct {
	id  int64
	res result
}

// Loop claims and runs jobs until a signal arrives, or, with once, until
// nothing runs and nothing queued can start. It returns how many jobs it ran.
func (w *Worker) Loop(once bool, logOut io.Writer) (int, error) {
	if w.Store.Dir == "" {
		return 0, fail(exitConfig, "KOMBINAT_DATA must name the module's data directory: run through kombinat")
	}
	ctx, stopSignals := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stopSignals()
	if err := w.Store.beat(w.Name); err != nil {
		return 0, err
	}
	defer w.Store.forget(w.Name)
	for _, j := range w.Sweep() {
		fmt.Fprintf(logOut, "job %d: %s\n", j.ID, j.Error)
	}
	wake := make(chan struct{}, 1)
	if w.Bus.Has() && !once {
		wctx, cancel := context.WithCancel(ctx)
		defer cancel()
		go w.Bus.watchStamps(wctx, wake, w.Logf)
	}
	if !once {
		fmt.Fprintf(logOut, "worker %s: at most %d jobs at once, %d per agent\n", w.Name, w.Cfg.Limits.MaxParallel, w.Cfg.Limits.PerAgent)
	}
	done := make(chan finished, 64)
	live := map[int64]*running{}
	ran := 0
	poll := time.Duration(w.Cfg.Run.PollMS) * time.Millisecond
	lastSweep, lastCheck := time.Now(), time.Time{}
	recheck := true
	handle := func(f finished) {
		delete(live, f.id)
		w.finish(f.id, f.res)
		ran++
		fmt.Fprintf(logOut, "job %d: finished\n", f.id)
	}
	for {
		// 1. Results of adapters that ended.
	collect:
		for {
			select {
			case f := <-done:
				handle(f)
			default:
				break collect
			}
		}
		stopping := ctx.Err() != nil
		if stopping {
			break
		}
		if err := w.Store.beat(w.Name); err != nil {
			w.Logf("heartbeat: %v", err)
		}
		// 2. Cancel requests for our running jobs.
		if len(live) > 0 {
			if d, err := w.Store.Read(); err == nil {
				for _, j := range d.Jobs {
					if r, ok := live[j.ID]; ok && j.CancelBy != "" && r.reason() == "" {
						why := "cancel: stopped by " + j.CancelBy
						if j.CancelReason != "" {
							why += ": " + j.CancelReason
						}
						r.stop(why)
					}
				}
			}
		}
		// 3. Stamped approvals.
		select {
		case <-wake:
			recheck = true
		default:
		}
		if recheck || time.Since(lastCheck) >= time.Duration(w.Cfg.Gate.RecheckSeconds)*time.Second {
			recheck, lastCheck = false, time.Now()
			if w.Bus.Has() {
				if _, err := w.RefreshApprovals(); err != nil {
					w.Logf("approvals: %v", err)
				}
			}
		}
		// 4. Claim while the limits allow.
		for len(live) < w.Cfg.Limits.MaxParallel {
			c, err := w.claim()
			if err != nil {
				w.Logf("claiming: %v", err)
				break
			}
			if c == nil {
				break
			}
			if c.refused == "" && c.job.Approval != 0 {
				if err := w.Bus.approvalClaim(c.job.Approval, c.job.Tier, c.job.Digest, w.Cfg.Gate.Requester); err != nil {
					c.refused = "approval claim refused: " + err.Error()
				}
			}
			if c.refused != "" {
				w.finish(c.job.ID, result{err: c.refused})
				fmt.Fprintf(logOut, "job %d: failed: %s\n", c.job.ID, c.refused)
				continue
			}
			r, err := w.start(c, done)
			if err != nil {
				w.finish(c.job.ID, result{err: "starting the adapter: " + err.Error()})
				fmt.Fprintf(logOut, "job %d: failed to start: %v\n", c.job.ID, err)
				continue
			}
			live[c.job.ID] = r
			j := c.job
			w.emit("started", &j, fmt.Sprintf("job %d: agent %s started", j.ID, j.Agent), map[string]any{"worker": w.Name, "timeout_seconds": c.agent.TimeoutSeconds})
			w.syncTask(&j, StateRunning)
			fmt.Fprintf(logOut, "job %d: agent %s started\n", j.ID, j.Agent)
		}
		// 5. Abandoned jobs of dead workers.
		if time.Since(lastSweep) >= time.Duration(w.Cfg.Run.SweepSeconds)*time.Second {
			lastSweep = time.Now()
			for _, j := range w.Sweep() {
				fmt.Fprintf(logOut, "job %d: %s\n", j.ID, j.Error)
			}
		}
		if once && len(live) == 0 {
			break
		}
		select {
		case f := <-done:
			handle(f)
		case <-ctx.Done():
		case <-wake:
			recheck = true
		case <-time.After(poll):
		}
	}
	// Shutdown: stop every adapter; each job ends as failed, not "running".
	for _, r := range live {
		r.stop("the worker stopped during the job")
	}
	for len(live) > 0 {
		handle(<-done)
	}
	return ran, nil
}

// WorkDirs lists leftover work directories (for status).
func (w *Worker) workDirs() int {
	ents, _ := os.ReadDir(filepath.Join(w.Store.Dir, "work"))
	return len(ents)
}
