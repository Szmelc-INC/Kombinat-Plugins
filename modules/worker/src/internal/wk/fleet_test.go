package wk

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestWithParamsKeepsOneFlagEach(t *testing.T) {
	base := []string{"/a/claude.sh", "--access", "full", "--model", "sonnet"}
	got := withParams(base, "opus", "high")
	want := []string{"/a/claude.sh", "--access", "full", "--model", "opus", "--effort", "high"}
	if !slices.Equal(got, want) {
		t.Fatalf("got %q, want %q", got, want)
	}
	if !slices.Equal(base, []string{"/a/claude.sh", "--access", "full", "--model", "sonnet"}) {
		t.Fatalf("the agent's argv was changed in place: %q", base)
	}
	if got := withParams(base, "", ""); !slices.Equal(got, base) {
		t.Fatalf("no values must keep the argv, got %q", got)
	}
	// A trailing --model without a value is not replaced past the end.
	if got := withParams([]string{"x", "--model"}, "m", ""); !slices.Equal(got, []string{"x", "--model", "--model", "m"}) {
		t.Fatalf("got %q", got)
	}
}

func TestCheckParams(t *testing.T) {
	a := Agent{Name: "c", Driver: "claude", Models: []string{"opus", "sonnet"}, Efforts: []string{}}
	if err := checkParams(a, "opus", ""); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct{ model, effort string }{
		{"haiku", ""},    // not allowed
		{"", "high"},     // empty effort list
		{"-opus", ""},    // reads as a flag
		{"op us", ""},    // bad characters
		{"opus; rm", ""}, // bad characters
	} {
		if err := checkParams(a, c.model, c.effort); err == nil {
			t.Errorf("model %q effort %q was accepted", c.model, c.effort)
		}
	}
	own := Agent{Name: "own", Models: []string{"opus"}}
	if err := checkParams(own, "opus", ""); err == nil {
		t.Error("a non-driver agent took a per-job model")
	}
}

func TestFromFleetTreatsTheAnswerAsData(t *testing.T) {
	w := testWorker(t, t.TempDir(), "w", "")
	ok := `{"name":"c","source":"config","driver":"claude","access":"full","command":["/x/claude.sh","--access","full"],"adapter":"claude","tier":"exec","pass_env":[],"models":["opus"],"efforts":[],"found":true}`
	a, err := w.fromFleet("c", ok)
	if err != nil {
		t.Fatal(err)
	}
	if a.Source != "fleet:config" || a.Access != "full" || a.TimeoutSeconds != w.Cfg.Run.TimeoutSeconds {
		t.Fatalf("got %+v", a)
	}
	for name, raw := range map[string]string{
		"not found":        `{"name":"c","command":["x"],"tier":"read","access":"read","found":false,"missing":"x is not on PATH"}`,
		"other name":       `{"name":"d","command":["x"],"tier":"read","access":"read","found":true}`,
		"secret env":       `{"name":"c","command":["x"],"tier":"read","access":"read","pass_env":["OPENAI_API_KEY"],"found":true}`,
		"full below exec":  `{"name":"c","driver":"claude","command":["x"],"tier":"write","access":"full","found":true}`,
		"odd access":       `{"name":"c","command":["x"],"tier":"read","access":"root","found":true}`,
		"models no driver": `{"name":"c","command":["x"],"tier":"read","access":"read","models":["m"],"found":true}`,
		"bad model value":  `{"name":"c","driver":"ollama","command":["x"],"tier":"read","access":"read","models":["-rf"],"found":true}`,
		"no command":       `{"name":"c","command":[],"tier":"read","access":"read","found":true}`,
		"not json":         `ok`,
	} {
		if _, err := w.fromFleet("c", raw); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

// Without a bus the worker falls back to its own list, and a fleet agent's
// fields never come from the worker's config.
func TestLookupFallsBackWithoutBus(t *testing.T) {
	w := testWorker(t, t.TempDir(), "w", `{"agents":[{"name":"own","command":["cat"],"tier":"read"}]}`)
	a, note, err := w.LookupAgent("own")
	if err != nil || note == "" || a.Source != "worker" || a.Access != "" {
		t.Fatalf("got %+v, %q, %v", a, note, err)
	}
	if _, _, err := w.LookupAgent("nobody"); exitCode(err) != exitNotFound {
		t.Fatalf("unknown agent: %v", err)
	}
	if _, err := w.Enqueue(EnqueueRequest{Agent: "own", Prompt: "p", Dir: t.TempDir()}); err == nil {
		t.Fatal("--dir was accepted for an agent without full access")
	}
	if _, err := w.Enqueue(EnqueueRequest{Agent: "own", Prompt: "p", Model: "m"}); err == nil {
		t.Fatal("--model was accepted for an agent of the worker's own list")
	}
}

func TestCheckDir(t *testing.T) {
	base, _ := filepath.EvalSymlinks(t.TempDir())
	root := filepath.Join(base, "kombinat")
	data := filepath.Join(root, "var", "modules", "worker")
	work := filepath.Join(base, "projects", "app")
	for _, d := range []string{data, filepath.Join(root, "secrets"), work} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	link := filepath.Join(base, "projects", "link")
	if err := os.Symlink(work, link); err != nil {
		t.Fatal(err)
	}
	sneaky := filepath.Join(base, "projects", "sneaky")
	if err := os.Symlink(root, sneaky); err != nil {
		t.Fatal(err)
	}
	t.Setenv("KOMBINAT_ROOT", "")
	w := testWorker(t, data, "w", "")
	if _, err := w.CheckDir(work); err == nil || !strings.Contains(err.Error(), "workdir.roots is empty") {
		t.Fatalf("empty roots: %v", err)
	}
	w = testWorker(t, data, "w", `{"workdir":{"roots":["`+base+`"]}}`)
	if got, err := w.CheckDir(work); err != nil || got != work {
		t.Fatalf("plain: %q %v", got, err)
	}
	if got, err := w.CheckDir(link); err != nil || got != work {
		t.Fatalf("a symlink resolves to its target: %q %v", got, err)
	}
	for name, p := range map[string]string{
		"relative":         "projects/app",
		"missing":          filepath.Join(base, "nope"),
		"a file":           filepath.Join(base, "projects", "file"),
		"the root":         root,
		"inside the root":  filepath.Join(root, "secrets"),
		"above the root":   base,
		"link to the root": sneaky,
		"outside roots":    os.TempDir(),
	} {
		if name == "a file" {
			_ = os.WriteFile(p, []byte("x"), 0o600)
		}
		if got, err := w.CheckDir(p); err == nil {
			t.Errorf("%s: accepted as %q", name, got)
		}
	}
	if _, err := LoadConfig(`{"workdir":{"roots":["relative/path"]}}`); err == nil {
		t.Error("a relative root was accepted")
	}
}

// A job in a chosen directory runs there, keeps the agent's files and never
// has that directory removed; only the scratch directory goes.
func TestStartKeepsTheChosenDirectory(t *testing.T) {
	dir := t.TempDir()
	chosen, _ := filepath.EvalSymlinks(t.TempDir())
	if err := os.WriteFile(filepath.Join(chosen, "keep.txt"), []byte("mine"), 0o600); err != nil {
		t.Fatal(err)
	}
	w := testWorker(t, dir, "w", "")
	c := &claimed{job: Job{ID: 7, Dir: chosen},
		agent:  Agent{Name: "t", Command: []string{"sh", "-c", `echo made > made.txt; echo "$TMPDIR" > tmp.txt; pwd`}, TimeoutSeconds: 30},
		prompt: "x"}
	done := make(chan finished, 1)
	if _, err := w.start(c, done); err != nil {
		t.Fatal(err)
	}
	f := <-done
	if f.res.err != "" || f.res.output != chosen {
		t.Fatalf("ran in %q (%s), want %q", f.res.output, f.res.err, chosen)
	}
	for _, n := range []string{"keep.txt", "made.txt"} {
		if _, err := os.Stat(filepath.Join(chosen, n)); err != nil {
			t.Errorf("%s is gone from the chosen directory: %v", n, err)
		}
	}
	tmp, _ := os.ReadFile(filepath.Join(chosen, "tmp.txt"))
	scratch := strings.TrimSpace(string(tmp))
	if !strings.HasPrefix(scratch, dir) {
		t.Errorf("TMPDIR %q is not the scratch directory under %s", scratch, dir)
	}
	if _, err := os.Stat(scratch); !os.IsNotExist(err) {
		t.Errorf("the scratch directory %s was left behind: %v", scratch, err)
	}
}

// A spinner's frames and escapes leave only the lines a human would read.
func TestTermText(t *testing.T) {
	in := "\x1b[?25l⠙ \x1b[?25h\x1b[?25l\x1b[2K\x1b[1G⠹ \x1b[2K\x1b[1Gpulling manifest\r50%\r100%\n\x1b[31mError: model \"x\" not found\x1b[0m\n"
	want := "100%\nError: model \"x\" not found"
	if got := termText(in); got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
	if got := termText("plain\nlines\n"); got != "plain\nlines" {
		t.Fatalf("plain text changed: %q", got)
	}
	if got := lastLine(termText("⠋ ⠙ ⠹\n")); got != "" {
		t.Fatalf("a spinner alone left %q", got)
	}
}
