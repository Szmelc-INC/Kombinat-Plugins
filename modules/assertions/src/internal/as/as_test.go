package as

import (
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

func config(t *testing.T, roots ...string) Config {
	t.Helper()
	t.Setenv("KOMBINAT_CONFIG", "")
	t.Setenv("KOMBINAT_ACTOR", "")
	t.Setenv("KOMBINAT_EVENTS", "")
	c, err := loadConfig()
	if err != nil {
		t.Fatal(err)
	}
	c.Paths.Roots = roots
	return c
}

func want(t *testing.T, c Config, a Assertion, dir, verdict, evidence string) Result {
	t.Helper()
	if err := a.check(); err != nil {
		t.Fatalf("%+v: %v", a, err)
	}
	r := c.run(a, dir)
	if r.Verdict != verdict || !strings.Contains(r.Evidence, evidence) {
		t.Errorf("%+v in %s: %s (%s), want %s (%s)", a, dir, r.Verdict, r.Evidence, verdict, evidence)
	}
	return r
}

func write(t *testing.T, path, text string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestFiles(t *testing.T) {
	top := t.TempDir()
	root := filepath.Join(top, "root")
	c := config(t, root)
	write(t, filepath.Join(root, "p", "a.md"), "# Title\nbody hunter2\n")
	write(t, filepath.Join(root, "p", "good.json"), `{"a": [1, 2]}`)
	write(t, filepath.Join(root, "p", "bad.json"), `{"a": hunter2}`)
	write(t, filepath.Join(root, "p", "big"), strings.Repeat("x", 2<<20))
	write(t, filepath.Join(root, "p", ".env"), "KEY=hunter2")
	write(t, filepath.Join(top, "outside"), "hunter2")
	p := filepath.Join(root, "p")
	for name, to := range map[string]string{"out": "../../outside", "in": "a.md", "env.txt": ".env", "up": "../.."} {
		if err := os.Symlink(to, filepath.Join(p, name)); err != nil {
			t.Fatal(err)
		}
	}
	if err := syscall.Mkfifo(filepath.Join(p, "pipe"), 0o644); err != nil {
		t.Fatal(err)
	}
	f := func(path, matches string, not bool) Assertion {
		return Assertion{Kind: "file", Path: path, Matches: matches, Not: not}
	}
	want(t, c, f("a.md", "", false), p, True, "is there")
	want(t, c, f("p/a.md", "", false), root, True, "is there")
	want(t, c, f("a.md", "(?m)^body", false), p, True, "matches")
	want(t, c, f("a.md", "^body", false), p, False, "does not match")
	want(t, c, f("nope", "", false), p, False, "not there")
	want(t, c, f("nope", "", true), p, True, "opposite")
	want(t, c, f("a.md/x", "", false), p, False, "not there")
	want(t, c, f("big", "", false), p, True, "bytes")
	want(t, c, f("big", "x", false), p, Unknown, "file_max_bytes")
	want(t, c, f("big", "x", true), p, Unknown, "file_max_bytes")
	want(t, c, f("pipe", "x", false), p, Unknown, "no regular file")
	want(t, c, f("a.md", "", false), filepath.Join(root, "gone"), Unknown, "not there")

	// Links, the outside and secrets are unknown whether they are there or not, also turned round.
	for _, path := range []string{"out", "in", "env.txt", "up/outside"} {
		want(t, c, f(path, "", false), p, Unknown, "link")
		want(t, c, f(path, "", true), p, Unknown, "link")
	}
	for _, path := range []string{".env", ".ENV.local", ".git/config", "x/id_rsa", "secrets/a", "server.PEM", "nothere/.ssh/x", "ENV~1", "core.local.toml"} {
		want(t, c, f(path, "", false), p, Unknown, "never looked at")
		want(t, c, f(path, "hunter", true), p, Unknown, "never looked at")
	}
	want(t, c, f("outside", "", false), top, Unknown, "outside of paths.roots")
	want(t, c, f("outside", "", false), root+"/..", Unknown, "outside of paths.roots")
	want(t, c, f("outside", "", false), p+"/up", Unknown, "link")
	want(t, c, f("a.md", "", false), "", Unknown, "no directory")
	want(t, config(t), f("a.md", "", false), p, Unknown, "outside of paths.roots")
	c.Paths.Deny = []string{"*.MD"}
	want(t, c, f("a.md", "", false), p, Unknown, "never looked at")

	want(t, c, Assertion{Kind: "json", Path: "good.json"}, p, True, "valid JSON")
	if r := want(t, c, Assertion{Kind: "json", Path: "bad.json"}, p, False, "byte 7"); strings.Contains(r.Evidence, "'h'") {
		t.Errorf("the evidence quotes the file: %s", r.Evidence)
	}
	// A directory that the human named in the config needs no root.
	want(t, config(t), Assertion{Kind: "json", Path: "good.json", Dir: p}, "", True, "valid JSON")
	// A root may itself be reached through a link.
	if err := os.Symlink(root, filepath.Join(top, "alias")); err != nil {
		t.Fatal(err)
	}
	want(t, config(t, filepath.Join(top, "alias")), f("a.md", "", false), p, True, "is there")
	want(t, config(t, filepath.Join(top, "alias")), f("a.md", "", false), filepath.Join(top, "alias", "p"), True, "is there")
}

func TestDeclarationsAreChecked(t *testing.T) {
	for want, a := range map[string]Assertion{
		"kind must be":       {Kind: "shell"},
		"without a way out":  {Kind: "file", Path: "../x"},
		"path must name":     {Kind: "json", Path: "/etc/passwd"},
		"does not use port":  {Kind: "file", Path: "x", Port: 1},
		"needs clean, since": {Kind: "git"},
		"since must be":      {Kind: "git", Since: "--all"},
		"1 to 65535":         {Kind: "port", Port: 70000},
		"matches:":           {Kind: "file", Path: "x", Matches: "("},
		"must be argv":       {Kind: "command", Command: []string{"./run"}},
		"seconds must be":    {Kind: "command", Command: []string{"true"}, Seconds: 26},
	} {
		if err := a.check(); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%+v: %v, want %q", a, err, want)
		}
	}
	for _, raw := range []string{`{"assertions":[{"name":"a","kind":"file","path":"x","mathces":"y"}]}`, `{"assertions":[{"name":"a","kind":"git"}]}`,
		`{"paths":{"roots":["/"]}}`, `{"paths":{"deny":["a/b"]}}`, `{"limits":{"command_seconds":26}}`,
		`{"assertions":[{"name":"a","kind":"port","port":1},{"name":"a","kind":"port","port":2}]}`} {
		t.Setenv("KOMBINAT_CONFIG", raw)
		if _, err := loadConfig(); codeOf(err) != "config" {
			t.Errorf("%s: %v", raw, err)
		}
	}
}

func TestPort(t *testing.T) {
	c := config(t)
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	n := l.Addr().(*net.TCPAddr).Port
	want(t, c, Assertion{Kind: "port", Port: n}, "", True, "answers")
	l.Close()
	want(t, c, Assertion{Kind: "port", Port: n}, "", False, "nothing answers")
	want(t, c, Assertion{Kind: "port", Port: n, Not: true}, "", True, "opposite")
}

func TestCommand(t *testing.T) {
	dir := t.TempDir()
	c := config(t, dir)
	t.Setenv("KOMBINAT_CONFIG", `{"x":"hunter2"}`)
	sh := func(script string, seconds int) Assertion {
		return Assertion{Kind: "command", Command: []string{"sh", "-c", script}, Seconds: seconds}
	}
	want(t, c, sh("exit 0", 0), dir, True, "exit 0")
	want(t, c, sh("echo hunter2; exit 3", 0), dir, False, "exit 3")
	want(t, c, sh("kill -9 $$", 0), dir, Unknown, "without an exit code")
	want(t, c, sh("exit 0", 0), "/", Unknown, "outside of paths.roots")
	want(t, c, sh(`[ -z "$KOMBINAT_CONFIG" ] && [ "$PWD" = "`+dir+`" ]`, 0), dir, True, "exit 0")
	want(t, c, Assertion{Kind: "command", Command: []string{"no-such-program-here"}}, dir, Unknown, "not be started")
	start := time.Now()
	want(t, c, sh("sleep 60 & echo $! >child; wait", 1), dir, Unknown, "stopped after 1 s")
	want(t, c, sh("sleep 60 & echo $! >left; exit 0", 5), dir, True, "exit 0")
	if time.Since(start) > 10*time.Second {
		t.Error("a child held the check")
	}
	for _, name := range []string{"child", "left"} {
		raw, _ := os.ReadFile(filepath.Join(dir, name))
		pid, _ := strconv.Atoi(strings.TrimSpace(string(raw)))
		if pid == 0 {
			t.Fatalf("%s: no process id", name)
		}
		gone := false
		for range 100 {
			stat, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
			if gone = err != nil || strings.Contains(string(stat), ") Z "); gone {
				break
			}
			time.Sleep(20 * time.Millisecond)
		}
		if !gone {
			t.Errorf("%s: process %d is still there", name, pid)
		}
	}
}

func TestGit(t *testing.T) {
	top := t.TempDir()
	root := filepath.Join(top, "root")
	repo := filepath.Join(root, "repo")
	c := config(t, root)
	g := func(dir string, args ...string) string {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", dir, "-c", "user.name=t", "-c", "user.email=t@example.invalid"}, args...)...)
		cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	clean := Assertion{Kind: "git", Clean: true}
	write(t, filepath.Join(repo, "sub", "a"), "a")
	want(t, c, clean, repo, Unknown, "no git repository")
	g(repo, "init", "-q", "-b", "main")
	want(t, c, clean, repo, False, "1 paths")
	want(t, c, Assertion{Kind: "git", Since: "2020-01-01T00:00:00Z"}, repo, False, "no commit yet")
	g(repo, "add", ".")
	g(repo, "commit", "-qm", "one")
	one := want(t, c, clean, filepath.Join(repo, "sub"), True, "clean")
	if one.Head != g(repo, "rev-parse", "HEAD") {
		t.Errorf("head %q", one.Head)
	}
	since := Assertion{Kind: "git", Since: one.Head, Clean: true}
	want(t, c, since, repo, False, "no new commit; the tree is clean")
	write(t, filepath.Join(repo, "b"), "b")
	g(repo, "add", ".")
	g(repo, "commit", "-qm", "two")
	want(t, c, since, repo, True, "a new commit; the tree is clean")
	write(t, filepath.Join(repo, "c"), "c")
	want(t, c, since, repo, False, "1 paths")
	want(t, c, Assertion{Kind: "git", Clean: true, Not: true}, repo, True, "opposite")
	want(t, c, Assertion{Kind: "git", Since: strings.Repeat("ab", 20)}, repo, Unknown, "not in this repository")
	want(t, c, Assertion{Kind: "git", Since: "2020-01-01T00:00:00Z"}, repo, True, "a new commit")
	want(t, c, Assertion{Kind: "git", Since: time.Now().Add(time.Hour).Format(time.RFC3339)}, repo, False, "no new commit")
	want(t, c, Assertion{Kind: "git", Since: strings.Repeat("ab", 20), Clean: true}, repo, False, "1 paths") // false beats unknown
	os.Remove(filepath.Join(repo, "c"))

	// Nothing that the repository's settings name may run.
	run := filepath.Join(top, "run.sh")
	pwned := filepath.Join(top, "pwned")
	write(t, run, "#!/bin/sh\ntouch "+pwned+"\n")
	if err := os.Chmod(run, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"core.fsmonitor", "core.pager", "diff.external", "core.sshCommand"} {
		g(repo, "config", k, run)
	}
	g(repo, "config", "status.submoduleSummary", "true")
	want(t, c, clean, repo, True, "clean")
	g(repo, "config", "filter.x.clean", run)
	write(t, filepath.Join(repo, ".git", "info", "attributes"), "* filter=x\n")
	write(t, filepath.Join(repo, "b"), "B") // same size, so git would have to compare
	want(t, c, clean, repo, Unknown, "filter program")
	want(t, c, Assertion{Kind: "git", Since: one.Head}, repo, True, "a new commit")
	if _, err := os.Stat(pwned); err == nil {
		t.Error("a program named in the repository ran")
	}

	// A tree somewhere else, and a repository above the root, tell nothing.
	other := filepath.Join(root, "other")
	write(t, filepath.Join(other, "x"), "x")
	g(other, "init", "-q")
	g(other, "config", "core.worktree", top)
	want(t, c, clean, other, Unknown, "")
	g(top, "init", "-q")
	plain := filepath.Join(root, "plain")
	write(t, filepath.Join(plain, "x"), "x")
	want(t, c, clean, plain, Unknown, "no git repository")

	// A linked worktree is an ordinary place to work.
	second := filepath.Join(root, "second")
	h := filepath.Join(root, "h")
	write(t, filepath.Join(h, "a"), "a")
	g(h, "init", "-q")
	g(h, "add", ".")
	g(h, "commit", "-qm", "one")
	g(h, "worktree", "add", "-q", second)
	want(t, c, clean, second, True, "clean")
}
