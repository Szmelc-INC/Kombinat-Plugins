package ses

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func write(t *testing.T, s string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "a.jsonl")
	if err := os.WriteFile(p, []byte(s), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func said(i int, pad string) string {
	return fmt.Sprintf(`{"type":"user","message":{"content":"m%d%s"}}`+"\n", i, pad)
}

// Paging back must give every entry once and in order, across chunk borders.
func TestBackCoversEverything(t *testing.T) {
	var b strings.Builder
	big := strings.Repeat("x", 300<<10)
	for i := range 60 {
		b.WriteString(said(i, big))
		b.WriteString(`{"type":"api-request-blob","x":"` + big + `"}` + "\n")
	}
	p := write(t, b.String()+`{"type":"user","message":{"content":"unfinished`)
	var got []string
	end := int64(-1)
	for range 200 {
		page, err := back(p, end, 7)
		if err != nil {
			t.Fatal(err)
		}
		var now []string
		for _, e := range page.Entries {
			now = append(now, strings.TrimRight(e.Text, "x"))
		}
		got = append(now, got...)
		if !page.More {
			break
		}
		if end >= 0 && page.Start >= end {
			t.Fatalf("no progress at %d", end)
		}
		end = page.Start
	}
	for i := range 60 {
		if i >= len(got) || got[i] != fmt.Sprintf("m%d", i) {
			t.Fatalf("entry %d of %d is wrong: %v", i, len(got), got)
		}
	}
	if len(got) != 60 {
		t.Fatalf("%d entries, want 60", len(got))
	}
}

func TestForwardTakesWholeLines(t *testing.T) {
	first := said(1, "")
	p := write(t, first+said(2, "")+`{"type":"user"`)
	page, err := forward(p, int64(len(first)))
	if err != nil || len(page.Entries) != 1 || page.Entries[0].Text != "m2" || page.End != int64(len(first)+len(said(2, ""))) {
		t.Fatalf("%+v %v", page, err)
	}
}

func TestLineWithoutBreak(t *testing.T) {
	page, err := back(write(t, `{"type":"user"`), -1, 10)
	if err != nil || len(page.Entries) != 0 || page.More || page.End != 0 {
		t.Fatalf("%+v %v", page, err)
	}
}

func TestHumanText(t *testing.T) {
	for in, want := range map[string]string{
		"hello <system-reminder>x</system-reminder>":                           "hello",
		"<command-name>/model</command-name><command-args>opus</command-args>": "/model opus",
		"<task-notification>x</task-notification>":                             "",
		"<b>mine</b>": "<b>mine</b>",
		"<pasted_content id=\"1\">log</pasted_content>": "log",
	} {
		if got := humanText(in); got != want {
			t.Errorf("humanText(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestRedact(t *testing.T) {
	key := "gh" + "p_" + strings.Repeat("a1", 15)
	for _, in := range []string{key, "sk-" + strings.Repeat("ab", 12), `"password": "correct-horse"`, "API_KEY=abcdefgh1234", "Bearer " + strings.Repeat("z", 20)} {
		if got := redact(in); !strings.Contains(got, masked) {
			t.Errorf("%q was not masked", in)
		}
	}
	if s := "the token count is 12345678"; redact(s) != s {
		t.Errorf("plain text changed: %q", redact(s))
	}
}

func TestResumeQuoting(t *testing.T) {
	id := "11111111-aaaa"
	if got := resume("linux", "/work/a b", id, ""); got != "cd -- '/work/a b' && claude --resume "+id {
		t.Error(got)
	}
	for _, dir := range []string{"/work/'; rm x; '", "C:\\a’b", "/a\nb"} {
		if got := resume("windows", dir, id, ""); got != "" {
			t.Errorf("%q gave %q", dir, got)
		}
	}
}

func TestCompare(t *testing.T) {
	at := time.Now()
	s := func(st string) []Session { return []Session{{ID: "a", Status: st, Live: true, Title: "T"}} }
	what := func(cs []change) string {
		var w []string
		for _, c := range cs {
			w = append(w, c.What)
		}
		return strings.Join(w, ",")
	}
	step := func(m memory, now []Session, after time.Duration, want string) memory {
		t.Helper()
		at = at.Add(after)
		cs, next := compare(m, now, at, 30*time.Second)
		if what(cs) != want {
			t.Errorf("%q, want %q", what(cs), want)
		}
		return next
	}
	m := step(memory{}, s("working"), 0, "")
	m = step(m, s("working"), 20*time.Second, "")
	m = step(m, s("ready"), 20*time.Second, "finished")
	m = step(m, s("working"), 5*time.Second, "")
	m = step(m, s("ready"), 5*time.Second, "")
	m = step(m, s("waiting"), 5*time.Second, "waiting")
	m = step(m, s("waiting"), 5*time.Second, "")
	m = step(m, nil, 5*time.Second, "ended")
	m = step(m, s("ready"), 5*time.Second, "started")
	step(m, nil, time.Hour, "")
}

// A Windows directory is found under the mount, a Linux one as it is, and a
// directory that is not there gives nothing.
func TestLocalDir(t *testing.T) {
	mnt := t.TempDir()
	if err := os.MkdirAll(filepath.Join(mnt, "c", "Users", "me", "Desk"), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct{ host, dir, want string }{
		{"windows", `C:\Users\me\Desk`, filepath.Join(mnt, "c", "Users", "me", "Desk")},
		{"windows", `c:/Users/me/Desk/`, filepath.Join(mnt, "c", "Users", "me", "Desk")},
		{"windows", `D:\gone`, ""},
		{"windows", `\\server\share`, ""},
		{"windows", `C:`, ""},
		{"linux", mnt, mnt},
		{"linux", "relative", ""},
		{"linux", "", ""},
	} {
		if got := localDir(c.host, c.dir, mnt); got != c.want {
			t.Errorf("localDir(%q, %q) = %q, want %q", c.host, c.dir, got, c.want)
		}
	}
}
