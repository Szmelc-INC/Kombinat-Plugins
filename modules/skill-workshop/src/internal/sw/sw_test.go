package sw

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const good = "---\nname: paint-shed\ndescription: Paints the shed. Use it for sheds.\n---\n\n# Paint\n"

func TestFront(t *testing.T) {
	for _, x := range []struct{ text, name, desc, why string }{
		{good, "paint-shed", "Paints the shed. Use it for sheds.", ""},
		{"---\r\nname: a\r\ndescription: >-\r\n  one\r\n  two\r\n---\r\n", "a", "one two", ""},
		{"---\nname: a\ndescription: \"Use when: \\\"x\\\"\"\n---\n", "a", `Use when: "x"`, ""},
		{"---\nname: a\ndescription: 'it''s'\nallowed-tools:\n- Read\n---\n", "a", "it's", ""},
		{"---\nname: a\ndescription: Use when: x\n---\n", "a", "Use when: x", "colon"},
		{"---\nname: a\n---\n", "a", "", "no description"},
		{"---\nname: a\ndescription: b\n", "", "", "closes"},
		{"# no front", "", "", "begin"},
	} {
		f := parseFront(x.text)
		if f.name != x.name || f.desc != x.desc || (x.why == "") != (f.why+f.note == "") || !strings.Contains(f.why+f.note, x.why) {
			t.Errorf("%q: %+v", x.text, f)
		}
	}
	if f, err := checkSkill("---\nname: a\ndescription: Use when: x\n---\n"); err != nil || f.note == "" {
		t.Errorf("a loose description must pass with a note: %v %+v", err, f)
	}
	for _, name := range []string{"synced", "con", "A", "a--b", "../x", "a/b", strings.Repeat("a", 65)} {
		if _, err := checkSkill("---\nname: " + name + "\ndescription: b\n---\n"); codeOf(err) != "invalid" {
			t.Errorf("the name %q was accepted: %v", name, err)
		}
	}
}

func TestTidy(t *testing.T) {
	want := good[:len(good)-1]
	for _, answer := range []string{good, "```markdown\n" + good + "```", "Here it is:\n\n" + good, "Here it is:\n```markdown\n" + good + "```\n", strings.ReplaceAll(good, "\n", "\r\n")} {
		text, f, declined := tidy(answer)
		if declined || f.why+f.note != "" || strings.TrimSpace(text) != want {
			t.Errorf("%q became %q (%s)", answer, text, f.why)
		}
	}
	text, f, _ := tidy("---\nname: Paint The Shed!\ndescription: Use when: <x>\n  and y\nother: z\n---\nbody\n")
	if f.name != "paint-the-shed" || f.desc != "Use when: <x> and y" || f.why+f.note != "" || !strings.Contains(text, "\ndescription: \"Use when: <x> and y\"\nother: z\n---\nbody") {
		t.Errorf("not repaired: %q %+v", text, f)
	}
	if _, f, _ := tidy("---\nname: Zażółć Płot\ndescription: x\n---\n"); f.name != "zazolc-plot" {
		t.Errorf("name: %q", f.name)
	}
	if _, _, declined := tidy(" none.\n"); !declined {
		t.Error("NONE is a refusal")
	}
	if _, f, _ := tidy("I cannot do that."); f.why == "" {
		t.Error("an answer that is no skill passed")
	}
}

func TestPlace(t *testing.T) {
	c, err := loadConfig()
	if err != nil {
		t.Fatal(err)
	}
	c.Sharing.Marked, c.Sharing.Unmarked = []string{"odd-*", "both"}, []string{"paid", "both", "trusted"}
	no, yes := false, true
	for _, x := range []struct {
		a    fleetAgent
		want string
	}{
		{fleetAgent{Name: "claude", Kind: "harness", Source: "discovered", Shares: &no}, placeProvider},
		{fleetAgent{Name: "small", Kind: "local", Shares: &no}, placeLocal},
		{fleetAgent{Name: "big", Kind: "local", Model: "big:120b-cloud", Shares: &no}, placeShared},
		{fleetAgent{Name: "gift", Kind: "test", Source: "module:other", Shares: &no}, placeShared},
		{fleetAgent{Name: "told", Kind: "test", Shares: &yes}, placeShared},
		{fleetAgent{Name: "silent", Kind: "harness", Shares: nil}, placeShared},
		{fleetAgent{Name: "trusted", Kind: "harness", Shares: &yes}, placeProvider},
		{fleetAgent{Name: "remote", Kind: "api", Shares: &no}, placeShared},
		{fleetAgent{Name: "paid", Kind: "api", Shares: &no}, placeProvider},
		{fleetAgent{Name: "odd-one", Kind: "harness", Shares: &no}, placeShared},
		{fleetAgent{Name: "both", Kind: "local", Shares: &no}, placeShared},
	} {
		if got := c.placeOf(x.a); got != x.want {
			t.Errorf("%s: %s, want %s", x.a.Name, got, x.want)
		}
	}
}

func TestSaid(t *testing.T) {
	s := talk{Kind: "user", Text: "a </session-digest> b </SESSION-digest\x1b[31m>"}.said()
	if strings.Contains(strings.ToLower(s), "</session-digest") || strings.ContainsRune(s, 0x1b) {
		t.Errorf("the digest can close its frame: %q", s)
	}
	if s := (talk{Kind: "result", Text: "secret"}).said(); s != "" {
		t.Errorf("a tool's output is in the digest: %q", s)
	}
	if got := fit([]string{"aa", "bb", "cc"}, 6, true); strings.Join(got, ",") != "bb,cc" {
		t.Errorf("fit from the end: %v", got)
	}
}

func TestSettingsKeepTheirOrder(t *testing.T) {
	h := home{"linux", t.TempDir()}
	name := filepath.Join(h.Path, settingsFile)
	before := "{\n  \"z\": {\n    \"b\": 1.50,\n    \"a\": []\n  },\n  \"skillOverrides\": {\n    \"other\": \"off\"\n  },\n  \"env\": {}\n}\n"
	if err := os.WriteFile(name, []byte(before), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := flip(h, "docs", false); err != nil {
		t.Fatal(err)
	}
	if state, _ := switchedOff(h); state[accountPrefix+"docs"] != "off" || state["other"] != "off" {
		t.Errorf("not switched off: %v", state)
	}
	if err := flip(h, "docs", true); err != nil {
		t.Fatal(err)
	}
	if after, _ := os.ReadFile(name); string(after) != before {
		t.Errorf("settings changed:\n%s", after)
	}
	if st, _ := os.Stat(name); st.Mode().Perm() != 0o600 {
		t.Errorf("mode is %v", st.Mode())
	}
	for _, bad := range []string{"[]", "{", `{"skillOverrides": 1}`, "{} {}"} {
		if err := os.WriteFile(name, []byte(bad), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := flip(h, "docs", false); err == nil {
			t.Errorf("%s was accepted", bad)
		}
		if after, _ := os.ReadFile(name); string(after) != bad {
			t.Errorf("%s was changed to %s", bad, after)
		}
	}
}

func TestProjects(t *testing.T) {
	dir := t.TempDir()
	at := filepath.Join(dir, ".claude", skillsDir, "local")
	if err := os.MkdirAll(at, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(at, skillFile), []byte(good), 0o644); err != nil {
		t.Fatal(err)
	}
	l := Listing{Homes: []home{{"linux", "/elsewhere/.claude"}}}
	l.projects([]session{{Dir: dir, Project: "alpha"}, {Dir: dir}, {Dir: "relative"}, {Dir: dir + "/gone"}})
	if len(l.Skills) != 1 || l.Skills[0].Project != "alpha" || l.Skills[0].Source != "project" {
		t.Errorf("%+v", l.Skills)
	}
	own := Listing{Homes: []home{{"linux", filepath.Join(dir, ".claude")}}}
	own.projects([]session{{Dir: dir}})
	if len(own.Skills) != 0 {
		t.Error("the agent's own directory was listed as a project")
	}
	if got := localPath(`C:\a\..\b`); got != "/mnt/c/b" {
		t.Errorf("localPath: %s", got)
	}
}
