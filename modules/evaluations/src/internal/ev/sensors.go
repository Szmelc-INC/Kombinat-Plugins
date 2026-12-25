package ev

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// job is what `worker --json show` answers, as far as it is read here.
type job struct {
	ID          int64  `json:"id"`
	Agent       string `json:"agent"`
	Adapter     string `json:"adapter"` // the fleet's pool
	Title       string `json:"title"`
	State       string `json:"state"`
	RequestedBy string `json:"requested_by"`
	Started     string `json:"started_at"`
	Finished    string `json:"finished_at"`
	WallMS      int64  `json:"wall_ms"`
	Truncated   bool   `json:"output_truncated"`
	Error       string `json:"error"`
	Dir         string `json:"dir"`
	Prompt      string `json:"prompt"`
}

func (j job) finished() bool { return j.State == "done" || j.State == "failed" }

// reading is what the sensors say. An empty Verdict is a question: the
// sensors never pass work, because an agent wrote everything that speaks for it.
type reading struct {
	Verdict  string
	Fixes    []string
	Counts   bool
	Question string
	Facts    []Fact
	Commits  []Commit
	Diff     string // for the judge, not kept
}

var (
	reportRe = regexp.MustCompile(`(?mi)^[^\w\n]*STATUS:[^\w\n]*(DONE|PARTIAL|BLOCKED)\b`)
	// asksReport finds the request for a closing report in the job's prompt.
	asksReport = regexp.MustCompile(`(?mi)^[^\w\n]*STATUS:.*\b(DONE|PARTIAL|BLOCKED)\b`)
	ownVerdict = regexp.MustCompile(`(?i)\bverdict\b["'*]*\s*[:=]\s*["'*]*(pass|partial|fail)`)
)

func (c Config) sense(ctx context.Context, j job, output string, readable bool) reading {
	r := reading{Counts: true, Facts: []Fact{}, Fixes: []string{}}
	fact := func(key, level, format string, a ...any) {
		r.Facts = append(r.Facts, Fact{key, level, fmt.Sprintf(format, a...)})
	}
	if j.State == "failed" {
		r.Verdict = Failed
		fact("exit", "bad", "the job failed: %s", c.line(j.Error, 300))
		if strings.HasPrefix(j.Error, "abandoned") || (c.limit != nil && c.limit.MatchString(j.Error)) {
			r.Counts = false
			fact("cause", "warn", "a stopped worker or a rate limit, not the agent's work: it does not count for its quality")
		}
		return r
	}
	fact("exit", "ok", "the job ended without an error after %d s", j.WallMS/1000)
	if !readable {
		fact("answer", "warn", "the answer cannot be read back from the worker")
	} else {
		fact("answer", "ok", "the answer has %d bytes", len(output))
	}
	if j.Truncated {
		fact("answer.cut", "warn", "the worker cut the answer at its limit")
	}
	if ownVerdict.MatchString(output) {
		fact("answer.verdict", "warn", "the answer names a verdict of its own: it is ignored")
	}

	report := ""
	if m := reportRe.FindAllStringSubmatch(output, -1); m != nil {
		report = strings.ToUpper(m[len(m)-1][1])
	}
	switch {
	case report == "PARTIAL" || report == "BLOCKED":
		fact("report", "warn", "the closing report says %s", report)
		r.Verdict = Partial
		r.Fixes = append(r.Fixes, "Finish what the closing report lists as left: the agent itself reports "+report+".")
	case report != "":
		fact("report", "ok", "the closing report says %s", report)
	case readable && (c.Sensors.RequireReport || asksReport.MatchString(j.Prompt)):
		fact("report", "warn", "no closing report, although one was asked for")
		r.Verdict = Partial
		r.Fixes = append(r.Fixes, "End the answer with the closing report: STATUS: DONE, PARTIAL or BLOCKED, and what is left.")
	default:
		fact("report", "ok", "no closing report, and none was asked for")
	}

	if j.Dir != "" {
		c.senseGit(ctx, j, &r, fact)
	}
	if r.Verdict == "" {
		r.Question = "nothing measured speaks against the work: whether it answers the request is open"
	}
	return r
}

// senseGit looks at the commits made in the job's directory while it ran.
// The worker lets one job at a time into a directory, but a human may commit
// there too, so the fact says "during the job".
func (c Config) senseGit(ctx context.Context, j job, r *reading, fact func(string, string, string, ...any)) {
	from, err1 := time.Parse(time.RFC3339, j.Started)
	to, err2 := time.Parse(time.RFC3339, j.Finished)
	if err1 != nil || err2 != nil {
		fact("commits", "warn", "the job has no times, so its commits cannot be told apart")
		return
	}
	if in, err := git(ctx, j.Dir, "", 1024, "rev-parse", "--is-inside-work-tree"); err != nil || strings.TrimSpace(in) != "true" {
		fact("commits", "warn", "the directory is no git repository: only the answer can be judged")
		return
	}
	const most = 50
	out, err := git(ctx, j.Dir, "", 1<<20, "rev-list", "--exclude=refs/remotes/*", "--exclude=refs/stash", "--all", "--reverse",
		"--max-count="+strconv.Itoa(most), "--max-age="+strconv.FormatInt(from.Unix(), 10), "--min-age="+strconv.FormatInt(to.Unix()+1, 10),
		"--no-commit-header", "--format=%H %s")
	if err != nil {
		fact("commits", "warn", "git could not list the commits")
		return
	}
	hashes := ""
	for l := range strings.Lines(out) {
		hash, subject, _ := strings.Cut(strings.TrimSpace(l), " ")
		if len(hash) < 40 {
			continue
		}
		hashes += hash + "\n"
		r.Commits = append(r.Commits, Commit{hash[:12], c.line(subject, 120)})
	}
	if len(r.Commits) == 0 {
		if c.Sensors.RequireCommit {
			fact("commits", "bad", "work in a directory, and nothing was committed during the job")
			r.Verdict, r.Fixes = Failed, []string{}
		} else {
			fact("commits", "warn", "work in a directory, and nothing was committed during the job")
		}
		return
	}
	plus := ""
	if len(r.Commits) == most {
		plus = " or more"
	}
	fact("commits", "ok", "%d%s commits during the job", len(r.Commits), plus)
	plain := []string{"diff-tree", "--stdin", "--no-commit-id", "-r", "--root", "--no-ext-diff", "--no-textconv", "--no-color"}
	if stat, err := git(ctx, j.Dir, hashes, 1<<20, append(plain, "--numstat")...); err == nil {
		files, added, removed := map[string]bool{}, 0, 0
		for l := range strings.Lines(stat) {
			f := strings.SplitN(strings.TrimRight(l, "\n"), "\t", 3)
			if len(f) == 3 {
				a, _ := strconv.Atoi(f[0])
				d, _ := strconv.Atoi(f[1])
				files[f[2]], added, removed = true, added+a, removed+d
			}
		}
		level := "ok"
		if len(files) == 0 {
			level = "warn"
		}
		fact("diff", level, "%d files changed, %d lines added, %d removed", len(files), added, removed)
	}
	if c.Judge.Enabled && c.Judge.DiffMaxBytes > 0 {
		r.Diff, _ = git(ctx, j.Dir, hashes, 1<<20, append(plain, "-p")...)
	}
}

// git runs one reading command. The repository belongs to an agent, so
// nothing its configuration names may run: no hooks, pagers, monitors,
// external diffs, text converters or fetches. The working tree is never
// looked at, because that could start its filters.
func git(ctx context.Context, dir, stdin string, max int64, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", append([]string{"--no-pager", "-c", "core.hooksPath=/dev/null", "-c", "core.fsmonitor=false",
		"-c", "protocol.allow=never", "-c", "log.showSignature=false", "-C", dir}, args...)...)
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=/nonexistent", "LC_ALL=C", "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null",
		"GIT_OPTIONAL_LOCKS=0", "GIT_NO_LAZY_FETCH=1", "GIT_NO_REPLACE_OBJECTS=1", "GIT_TERMINAL_PROMPT=0"}
	cmd.Stdin = strings.NewReader(stdin)
	cmd.WaitDelay = time.Second
	pipe, err := cmd.StdoutPipe()
	if err != nil {
		return "", err
	}
	if err := cmd.Start(); err != nil {
		return "", err
	}
	var out bytes.Buffer
	n, _ := io.Copy(&out, io.LimitReader(pipe, max))
	if n == max { // enough was read: the rest is not needed
		cancel()
		_ = cmd.Wait()
		return out.String(), nil
	}
	if err := cmd.Wait(); err != nil {
		return "", err
	}
	return out.String(), nil
}
