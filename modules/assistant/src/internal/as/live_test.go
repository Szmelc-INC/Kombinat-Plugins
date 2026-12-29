package as

import (
	"regexp"
	"strings"
	"testing"
)

func TestWritten(t *testing.T) {
	doc := `{"answer": "Zażółć \"to\"\n\u0142 \ud83d\ude00 x", "speech" : "Kr\\ótko", "actions": []}`
	last := ""
	for i := range len(doc) + 1 {
		a, whole, s := written(doc[:i])
		if whole != (i >= strings.Index(doc, `x"`)+2) || (s != "") != (i >= strings.Index(doc, `ko"`)+3) {
			t.Fatalf("%q: whole %v, speech %q", doc[:i], whole, s)
		}
		if a != "" {
			last = a
		}
	}
	if last != "Zażółć \"to\"\nł 😀 x" {
		t.Errorf("answer is %q", last)
	}
	for _, s := range []string{`{"look": [{"what": "answer"}], "answer": "x"}`, `plain "answer": "x"`, `{"answer": 3`, `{"answer" "x"`} {
		if a, _, _ := written(s); a != "" {
			t.Errorf("written(%q) = %q", s, a)
		}
	}
}

// Whatever is shown early is a beginning of the finished answer, and never holds half a secret.
func TestShown(t *testing.T) {
	c := config(t)
	full := "\nMasz 3 zadania, np. płot. Pierwsze czeka!\n\n1. Malowanie. Potem **okna**. \n2. hasło: \"tajne. bardzo tajne\" zostaje. password: 'a. b' Też token=abc123. Bearer abcdefghijklmnopqrstuvwxy koniec? Tak." + strings.Repeat(" Dalej jest dużo tekstu.", 400)
	for _, least := range []int{4, 2} {
		end, before, steps := c.text(full, maxAnswer), "", 0
		for i := range full {
			if i > 300 && i%97 != 0 { // the long tail only now and then
				continue
			}
			got := c.shown(full[:i], false)
			if !strings.HasPrefix(end, got) || !strings.HasPrefix(got, before) || strings.Contains(got, "tajne") || strings.Contains(got, "'a") || strings.Contains(got, "abc") {
				t.Fatalf("shown %q after %q, the end is %q", got, before, end[:200])
			}
			if got != before {
				before, steps = got, steps+1
			}
			for _, bad := range []string{"np.", "1.", "2."} {
				if strings.HasSuffix(got, bad) {
					t.Fatalf("cut after %q", bad)
				}
			}
		}
		if steps < least || c.shown(full, true) != end {
			t.Errorf("%d steps", steps)
		}
		c.masks = []*regexp.Regexp{regexp.MustCompile(`Pierwsze czeka`)}
	}
	if got := c.shown("Jedno zdanie. Dru", false); got != "" {
		t.Errorf("with the human's patterns only whole lines: %q", got)
	}
}

func TestLiveEnvAndArgs(t *testing.T) {
	t.Setenv("KOMBINAT_BUS", "x")
	t.Setenv("LIVE_TEST", "1")
	a := agent{Models: []string{"sonnet"}, PassEnv: []string{"LIVE_TEST"}}
	env, ok := liveEnv(a, "/d")
	if s := strings.Join(env, " "); !ok || strings.Contains(s, "KOMBINAT_") || !strings.Contains(s, "LIVE_TEST=1") {
		t.Errorf("env: %v %v", env, ok)
	}
	for _, name := range []string{"LIVE_ABSENT", "KOMBINAT_BUS"} {
		if _, ok := liveEnv(agent{PassEnv: []string{name}}, "/d"); ok {
			t.Errorf("started with %s", name)
		}
	}
	if args, ok := liveArgs(a, "sonnet", ""); !ok || !strings.Contains(strings.Join(args, "|"), "|--restricted|--tools||") || args[len(args)-1] != "sonnet" {
		t.Errorf("args: %v", args)
	}
	if _, ok := liveArgs(a, "opus", ""); ok {
		t.Error("a model the agent does not list")
	}
}
