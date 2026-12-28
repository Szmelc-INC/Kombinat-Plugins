package as

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

var errTooLong = errors.New("too much output")

// git looks at a repository that an agent may have prepared: only reading
// commands, and nothing its settings name may run.
func git(ctx context.Context, a Assertion, p place) finding {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	run := func(args ...string) (string, error) { return runGit(ctx, p, args...) }
	unknown := func(why string) finding {
		if ctx.Err() != nil {
			why = "git gave no answer in time"
		}
		return say(Unknown, "%s", why)
	}
	top, err := run("rev-parse", "--show-toplevel")
	top = strings.TrimSuffix(top, "\n")
	if err != nil {
		return unknown("the directory is no git repository with files")
	}
	// core.worktree may point anywhere: the tree must hold the directory and lie in the root.
	_, holds := below(top, p.real())
	if _, inside := below(p.base, top); !holds || !inside {
		return unknown("the repository's files lie outside of the directory's root")
	}
	head, err := run("rev-parse", "--verify", "--quiet", "HEAD^{commit}")
	head = strings.TrimSpace(head)
	if err != nil {
		if code(err) != 1 {
			return unknown("git could not read the last commit")
		}
		head = "" // no commit yet
	}
	list := []finding{}
	if a.Since != "" {
		list = append(list, newer(a, head, run, unknown))
	}
	if a.Clean {
		list = append(list, clean(run, unknown))
	}
	out := finding{verdict: True, head: head}
	var words []string
	for _, f := range list {
		words = append(words, f.evidence)
		if f.verdict == False || out.verdict == True {
			out.verdict = f.verdict
		}
	}
	out.evidence = strings.Join(words, "; ")
	if head != "" {
		out.evidence += "; HEAD " + head[:min(12, len(head))]
	}
	return out
}

func newer(a Assertion, head string, run func(...string) (string, error), unknown func(string) finding) finding {
	if head == "" {
		return say(False, "no commit yet")
	}
	args := []string{"rev-list", "--count", "--max-count=1"}
	if a.after.IsZero() {
		if _, err := run("cat-file", "-e", a.Since+"^{commit}"); err != nil {
			return unknown("the commit to compare with is not in this repository")
		}
		args = append(args, a.Since+"..HEAD", "--")
	} else {
		args = append(args, "--max-age="+strconv.FormatInt(a.after.Unix()+1, 10), "HEAD", "--")
	}
	n, err := run(args...)
	switch n = strings.TrimSpace(n); {
	case err != nil || (n != "0" && n != "1"):
		return unknown("git could not list the commits")
	case n == "0":
		return say(False, "no new commit")
	}
	return say(True, "a new commit")
}

func clean(run func(...string) (string, error), unknown func(string) finding) finding {
	// To compare files git would run the filters the repository's settings name.
	if _, err := run("config", "--includes", "--name-only", "--get-regexp", `^filter\.`); err == nil {
		return unknown("the repository's own settings name a filter program, which is not run")
	} else if code(err) != 1 {
		return unknown("git could not read the repository's settings")
	}
	out, err := run("status", "--porcelain=v1", "-z", "--untracked-files=normal", "--ignore-submodules=dirty", "--no-renames")
	switch {
	case errors.Is(err, errTooLong):
		return say(False, "very many files changed or not tracked")
	case err != nil:
		return unknown("git could not look at the files")
	case out == "":
		return say(True, "the tree is clean")
	}
	return say(False, "%d paths changed or not tracked", strings.Count(out, "\x00"))
}

func code(err error) int {
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		return exit.ExitCode()
	}
	return -1
}

func runGit(ctx context.Context, p place, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", append([]string{"--no-pager", "-c", "core.hooksPath=/dev/null", "-c", "core.fsmonitor=false",
		"-c", "protocol.allow=never", "-c", "status.submoduleSummary=false", "-C", p.real()}, args...)...)
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=/nonexistent", "LC_ALL=C", "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null",
		"GIT_CEILING_DIRECTORIES=" + filepath.Dir(p.base), "GIT_OPTIONAL_LOCKS=0", "GIT_NO_LAZY_FETCH=1", "GIT_NO_REPLACE_OBJECTS=1", "GIT_TERMINAL_PROMPT=0"}
	cmd.WaitDelay = time.Second
	pipe, err := cmd.StdoutPipe()
	if err != nil {
		return "", err
	}
	if err := cmd.Start(); err != nil {
		return "", err
	}
	const most = 1 << 20
	var out bytes.Buffer
	if n, _ := io.Copy(&out, io.LimitReader(pipe, most)); n == most {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		return "", errTooLong
	}
	return out.String(), cmd.Wait()
}
