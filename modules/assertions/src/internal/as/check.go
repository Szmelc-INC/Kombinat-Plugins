package as

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// The three verdicts. Whoever asks must treat everything but True as not held.
const (
	True    = "true"
	False   = "false"
	Unknown = "unknown"
)

// Result is what came of one assertion. Evidence never quotes a file or an output.
type Result struct {
	Name     string `json:"name,omitempty"`
	Kind     string `json:"kind"`
	Verdict  string `json:"verdict"`
	Evidence string `json:"evidence"`
	Head     string `json:"head,omitempty"` // git: the commit it looked at, for a later since
	TookMS   int64  `json:"took_ms"`
}

type finding struct{ verdict, evidence, head string }

func say(verdict, format string, a ...any) finding {
	return finding{verdict: verdict, evidence: fmt.Sprintf(format, a...)}
}

// run checks one assertion within its time. A check that hangs, for example on
// a dead network mount, is unknown.
func (c Config) run(a Assertion, dir string) Result {
	ctx, cancel := context.WithTimeout(context.Background(), wholeRequest)
	defer cancel()
	start := time.Now()
	got := make(chan finding, 1)
	go func() { got <- c.look(ctx, a, dir) }()
	f := say(Unknown, "no answer in %d s", int(wholeRequest.Seconds()))
	select {
	case f = <-got:
	case <-ctx.Done():
	}
	if a.Not {
		switch f.verdict {
		case True:
			f.verdict = False
		case False:
			f.verdict = True
		}
		f.evidence += " (asked for the opposite)"
	}
	return Result{a.Name, a.Kind, f.verdict, printable(f.evidence), f.head, time.Since(start).Milliseconds()}
}

func (c Config) look(ctx context.Context, a Assertion, dir string) finding {
	if a.Kind == "port" {
		return port(ctx, a.Port)
	}
	p, no := c.place(a, dir)
	if no != nil {
		return *no
	}
	defer p.root.Close()
	switch a.Kind {
	case "command":
		return c.command(ctx, a, p.real())
	case "git":
		return git(ctx, a, p)
	}
	return c.file(a, p)
}

// ---- places --------------------------------------------------------------------------

// Names that are never looked at, whatever a request says: even their
// existence stays unsaid. paths.deny adds to them.
var secretNames = []string{".env*", "*.env", ".git", ".ssh", ".gnupg", ".aws", ".azure", ".kube", ".docker", ".netrc", "_netrc", ".npmrc", ".pypirc", ".pgpass",
	".git-credentials", "secret", "secrets", "secrets.*", "credentials*", ".credentials*", "id_*", "*.pem", "*.key", "*.p12", "*.pfx", "*.kdbx", "*.token", "token-*", "*.local.toml",
	"*~[0-9]*"} // the last one: short names of Windows drives, which stand for other files

func (c Config) denied(rel string) bool {
	for _, part := range strings.Split(filepath.ToSlash(rel), "/") {
		part = strings.ToLower(part)
		for _, list := range [][]string{secretNames, c.Paths.Deny} {
			for _, p := range list {
				if ok, _ := filepath.Match(strings.ToLower(p), part); ok {
					return true
				}
			}
		}
	}
	return false
}

// place is a directory an assertion may look into. Files are opened through
// root, which the kernel's path walk cannot leave.
type place struct {
	root *os.Root
	base string // the root's real path
	dir  string // the directory, relative to it
}

func (p place) real() string { return filepath.Join(p.base, p.dir) }

func below(root, dir string) (string, bool) {
	rel, err := filepath.Rel(root, dir)
	return rel, err == nil && filepath.IsLocal(rel)
}

// place finds the directory: the assertion's own, which the human named, or the
// request's, which must lie in one of paths.roots.
func (c Config) place(a Assertion, dir string) (place, *finding) {
	no := func(format string, x ...any) (place, *finding) {
		f := say(Unknown, format, x...)
		return place{}, &f
	}
	roots := c.Paths.Roots
	if a.Dir != "" {
		roots, dir = []string{a.Dir}, a.Dir
	}
	if dir == "" {
		return no("no directory was given")
	}
	dir = filepath.Clean(dir)
	for _, r := range roots {
		base, err := filepath.EvalSymlinks(r)
		if err != nil {
			continue
		}
		rel, ok := below(filepath.Clean(r), dir)
		if !ok {
			rel, ok = below(base, dir)
		}
		if !ok {
			continue
		}
		root, err := os.OpenRoot(base)
		if err != nil {
			return no("the directory cannot be opened")
		}
		p := place{root, base, rel}
		if rel != "." {
			info, f := c.walk(p, rel)
			if f == nil && (info == nil || !info.IsDir()) {
				x := say(Unknown, "the directory is not there")
				f = &x
			}
			if f != nil {
				root.Close()
				return place{}, f
			}
		}
		return p, nil
	}
	if a.Dir != "" {
		return no("the assertion's directory is not there")
	}
	return no("the directory lies outside of paths.roots")
}

// walk looks at a path part by part. It follows no link, so a harmless name
// cannot stand for a secret one. info is nil when nothing is there.
func (c Config) walk(p place, rel string) (fs.FileInfo, *finding) {
	no := func(why string) (fs.FileInfo, *finding) {
		f := say(Unknown, "%s", why)
		return nil, &f
	}
	if c.denied(rel) {
		return no("the path names a kind of file that is never looked at (secrets, git's own files, paths.deny)")
	}
	parts := strings.Split(filepath.ToSlash(rel), "/")
	var info fs.FileInfo
	for i := range parts {
		var err error
		info, err = p.root.Lstat(filepath.Join(parts[:i+1]...))
		switch {
		case errors.Is(err, fs.ErrNotExist), errors.Is(err, syscall.ENOTDIR):
			return nil, nil
		case err != nil:
			return no("the path cannot be looked at")
		case info.Mode()&fs.ModeSymlink != 0:
			return no("the path goes through a link, which is not followed")
		}
	}
	return info, nil
}

// ---- files -----------------------------------------------------------------------------

func (c Config) file(a Assertion, p place) finding {
	rel := filepath.Join(p.dir, a.Path)
	info, no := c.walk(p, rel)
	switch {
	case no != nil:
		return *no
	case info == nil:
		return say(False, "%s is not there", a.Path)
	case !info.Mode().IsRegular():
		return say(Unknown, "%s is there but no regular file", a.Path) // neither present nor absent
	case a.Kind == "file" && a.matches == nil:
		return say(True, "%s is there, %d bytes", a.Path, info.Size())
	}
	most := int64(c.Limits.FileMaxBytes)
	if info.Size() > most {
		return say(Unknown, "%s has %d bytes, more than limits.file_max_bytes", a.Path, info.Size())
	}
	// Not blocking: the file may have become a pipe since the look.
	f, err := p.root.OpenFile(rel, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return say(Unknown, "%s cannot be read", a.Path)
	}
	defer f.Close()
	if now, err := f.Stat(); err != nil || !os.SameFile(info, now) {
		return say(Unknown, "%s changed while it was looked at", a.Path)
	}
	raw, err := io.ReadAll(io.LimitReader(f, most+1))
	if err != nil || int64(len(raw)) > most {
		return say(Unknown, "%s cannot be read whole within limits.file_max_bytes", a.Path)
	}
	if a.Kind == "json" {
		var v json.RawMessage
		if err := json.Unmarshal(raw, &v); err != nil {
			at := int64(0)
			var bad *json.SyntaxError
			if errors.As(err, &bad) {
				at = bad.Offset // the message itself would quote the file
			}
			return say(False, "%s is no valid JSON, first trouble at byte %d of %d", a.Path, at, len(raw))
		}
		return say(True, "%s is valid JSON, %d bytes", a.Path, len(raw))
	}
	if a.matches.Match(raw) {
		return say(True, "%s matches the pattern, %d bytes", a.Path, len(raw))
	}
	return say(False, "%s is there, %d bytes, and does not match the pattern", a.Path, len(raw))
}

// ---- a port ------------------------------------------------------------------------------

func port(ctx context.Context, n int) finding {
	where := strconv.Itoa(n)
	for _, host := range []string{"127.0.0.1", "::1"} {
		conn, err := (&net.Dialer{Timeout: 2 * time.Second}).DialContext(ctx, "tcp", net.JoinHostPort(host, where))
		if err == nil {
			// Without a listener the kernel may join a socket to itself.
			self := conn.LocalAddr().String() == conn.RemoteAddr().String()
			conn.Close()
			if self {
				continue
			}
			return say(True, "port %s answers on %s", where, host)
		}
		if host == "::1" && (errors.Is(err, syscall.EADDRNOTAVAIL) || errors.Is(err, syscall.ENETUNREACH) || errors.Is(err, syscall.EAFNOSUPPORT)) {
			continue // no IPv6 on this computer
		}
		if !errors.Is(err, syscall.ECONNREFUSED) {
			return say(Unknown, "port %s gave no clear answer on %s", where, host)
		}
	}
	return say(False, "nothing answers on port %s of loopback", where)
}

// ---- a command of the human ----------------------------------------------------------------

func (c Config) command(ctx context.Context, a Assertion, dir string) finding {
	seconds := a.Seconds
	if seconds == 0 {
		seconds = c.Limits.CommandSeconds
	}
	ctx, cancel := context.WithTimeout(ctx, time.Duration(seconds)*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, a.Command[0], a.Command[1:]...)
	cmd.Dir = dir
	// Nothing of the module's own reaches it: no config, no bus, no caller.
	for _, k := range []string{"PATH", "HOME", "LANG", "LC_ALL", "TMPDIR", "TZ"} {
		if v, ok := os.LookupEnv(k); ok {
			cmd.Env = append(cmd.Env, k+"="+v)
		}
	}
	// A group of its own, so that a time limit ends its children too. On Linux it
	// dies with this process, which needs the starting thread to stay.
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	cmd.SysProcAttr = ownGroup()
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	start := time.Now()
	if err := cmd.Start(); err != nil {
		return say(Unknown, "the command could not be started")
	}
	err := cmd.Wait()
	_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) // what it left behind
	took := time.Since(start).Round(100 * time.Millisecond)
	var exit *exec.ExitError
	switch {
	case ctx.Err() != nil:
		return say(Unknown, "the command was stopped after %d s", seconds)
	case err == nil:
		return say(True, "exit 0 after %s", took)
	case errors.As(err, &exit) && exit.ExitCode() > 0:
		return say(False, "exit %d after %s", exit.ExitCode(), took)
	}
	return say(Unknown, "the command ended without an exit code")
}
