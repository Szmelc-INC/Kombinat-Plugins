package ses

import (
	"encoding/json"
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
	rules := lostRules{20, time.Hour * 24}
	here := func(string) bool { return false }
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
		cs, next := compare(m, now, at, 30*time.Second, rules, here)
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

// What was open and is gone is kept, whatever the length of the pause, until it
// is open again; what a person did not lose is not.
func TestLost(t *testing.T) {
	at := time.Now()
	rules := lostRules{3, 24 * time.Hour}
	here := func(string) bool { return false }
	one := func(id string, pid int) Session {
		return Session{ID: id, Kind: "interactive", Status: "ready", Live: true, Title: id, Host: "linux", Dir: "/work", PID: pid, StartedAt: "s" + id, Resume: "claude --resume " + id, saved: true, source: "/src"}
	}
	ids := func(m memory) string {
		var w []string
		for _, g := range m.Lost {
			w = append(w, g.ID)
		}
		return strings.Join(w, ",")
	}
	look := func(m memory, after time.Duration, away func(string) bool, now ...Session) memory {
		at = at.Add(after)
		_, next := compare(m, now, at, 0, rules, away)
		return next
	}
	empty, program, test := one("c", 3), one("d", 4), one("e", 5)
	empty.saved, program.Entrypoint, test.Dir = false, "sdk-cli", "/tmp/x"
	m := look(memory{}, 0, here, one("a", 1), one("b", 2), empty, program, test)
	if ids(m) != "" {
		t.Fatalf("lost at the first look: %s", ids(m))
	}
	// a drive that is away closed nothing
	m = look(m, 5*time.Second, func(string) bool { return true })
	if ids(m) != "" || len(m.Sessions) != 5 {
		t.Fatalf("an unreadable source lost %q, %d left", ids(m), len(m.Sessions))
	}
	seen := m.At
	m = look(m, time.Hour, here)
	if ids(m) != "a,b" || !m.Lost[0].Seen.Equal(seen) {
		t.Fatalf("lost %q", ids(m))
	}
	if n := tell(m.Lost, m.At); n != 0 {
		t.Fatalf("told %d at once", n)
	}
	m = look(m, 5*time.Second, here)
	if n := tell(m.Lost, m.At); n != 2 {
		t.Fatalf("told %d, want 2", n)
	}
	m = look(m, 5*time.Second, here, one("a", 9))
	if n := tell(m.Lost, m.At); n != 0 || ids(m) != "b" {
		t.Fatalf("told %d, lost %q", n, ids(m))
	}
	// one window closed: kept, no news; the same window with another conversation: nothing lost
	m = look(m, 5*time.Second, here)
	m = look(m, 5*time.Second, here)
	if n := tell(m.Lost, m.At); n != 0 || ids(m) != "a,b" {
		t.Fatalf("told %d, lost %q", n, ids(m))
	}
	next := one("g", 6)
	next.StartedAt = "sf"
	m = look(m, 5*time.Second, here, one("f", 6))
	m = look(m, 5*time.Second, here, next)
	if ids(m) != "a,b" {
		t.Fatalf("a window that went on lost %q", ids(m))
	}
	// number and age are bounded
	m = look(m, 5*time.Second, here, one("h", 7), one("i", 8))
	m = look(m, 5*time.Second, here)
	if len(m.Lost) != 3 || m.Lost[0].ID != "h" {
		t.Fatalf("lost %q", ids(m))
	}
	if m = look(m, 48*time.Hour, here); ids(m) != "" {
		t.Fatalf("too old: %q", ids(m))
	}
}

// A background session whose process went away while it worked is lost; one that finished is not.
func TestLostBackground(t *testing.T) {
	at := time.Now()
	b := Session{ID: "11111111-aaaa", Kind: "background", Status: "working", Live: true, Host: "linux", Dir: "/work", PID: 1, Resume: "claude attach aa", saved: true}
	_, m := compare(memory{}, []Session{b}, at, 0, lostRules{9, time.Hour}, func(string) bool { return false })
	b.Live, b.Status, b.PID = false, "done", 0
	_, done := compare(m, []Session{b}, at.Add(time.Second), 0, lostRules{9, time.Hour}, func(string) bool { return false })
	b.cut = true
	_, cut := compare(m, []Session{b}, at.Add(time.Second), 0, lostRules{9, time.Hour}, func(string) bool { return false })
	if len(done.Lost) != 0 || len(cut.Lost) != 1 || !strings.HasSuffix(cut.Lost[0].Resume, "claude --resume 11111111-aaaa") {
		t.Fatalf("%+v %+v", done.Lost, cut.Lost)
	}
}

// A computer that stops while the memory is written leaves one that can be read.
func TestMemorySurvivesBrokenFile(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("KOMBINAT_DATA", dir)
	put := func(id string) {
		t.Helper()
		if err := saveMemory(memory{At: time.Now(), Sessions: map[string]past{id: {Live: true}}}); err != nil {
			t.Fatal(err)
		}
	}
	has := func(id string) {
		t.Helper()
		if m := loadMemory(); len(m.Sessions) != 1 || !m.Sessions[id].Live {
			t.Fatalf("want %s: %+v", id, m)
		}
	}
	put("a")
	put("b")
	has("b")
	for _, broken := range []string{"", "{\"at\":", strings.Repeat("\x00", 200)} {
		if err := os.WriteFile(filepath.Join(dir, memoryFile), []byte(broken), 0o600); err != nil {
			t.Fatal(err)
		}
		has("a")
	}
	put("c") // the broken file does not replace the good copy
	has("c")
	os.Remove(filepath.Join(dir, memoryFile)) // stopped between the two renames
	has("a")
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

func TestHandedOverMessage(t *testing.T) {
	line := func(text string) []byte {
		b, _ := json.Marshal(map[string]any{"type": "attachment", "timestamp": "2027-01-01T10:00:00Z",
			"attachment": map[string]any{"type": "hook_additional_context", "content": []string{text}}})
		return b
	}
	es := entries(line("--- message from the human, ab12 ---\nUse larch.\n\n<b>not pine</b>\n\n--- end of the message, ab12 ---"), 7)
	if len(es) != 1 || es[0].Kind != "user" || es[0].Text != "Use larch.\n\n<b>not pine</b>" || es[0].Offset != 7 {
		t.Fatalf("a message handed over while the agent worked: %+v", es)
	}
	for _, other := range []string{"a note of the human's own hook", "--- message from the human, ab12 ---\nx\n--- end of the message, ffff ---"} {
		if es := entries(line(other), 0); len(es) != 0 {
			t.Fatalf("shown as the human's: %+v", es)
		}
	}
}
