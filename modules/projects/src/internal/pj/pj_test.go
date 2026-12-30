package pj

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLocalPath(t *testing.T) {
	for in, want := range map[string]string{
		`C:\Work\Garden`: "/mnt/c/Work/Garden", "c:/Work/": "/mnt/c/Work", "/mnt/C/a": "/mnt/c/a", ` D:\a\..\b `: "/mnt/d/b",
		`\\wsl.localhost\Any\srv\x`: "/srv/x", `//wsl$/Any/srv`: "/srv", "/srv/a//b/": "/srv/a/b", `/srv/a\b`: `/srv/a\b`,
	} {
		if got, err := localPath(in); err != nil || got != want {
			t.Errorf("localPath(%q) = %q, %v, want %q", in, got, err, want)
		}
	}
	for _, in := range []string{"", "a/b", "C:x", `\\server\share`, "/a\nb", "/a\u202eb"} {
		if got, err := localPath(in); err == nil {
			t.Errorf("localPath(%q) = %q, want an error", in, got)
		}
	}
	if got := windowsPath("/mnt/c/Work/a"); got != `C:\Work\a` {
		t.Error(got)
	}
}

func TestWithin(t *testing.T) {
	dir := t.TempDir()
	real := filepath.Join(dir, "real")
	if err := os.MkdirAll(filepath.Join(real, "sub"), 0o700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "link")
	if err := os.Symlink(real, link); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		dir, folder string
		want        bool
	}{
		{real, real, true}, {real + "/sub", real, true}, {link + "/sub", real, true}, {real + "/sub", link, true}, {link + "/not/there", real, true},
		{real + "ly", real, false}, {dir, real, false}, {"/mnt/q/WORK/a", "/mnt/q/work", true}, {"/srv/WORK/a", "/srv/work", false},
	} {
		if got := placeAt(c.dir).within(placeAt(c.folder)) > 0; got != c.want {
			t.Errorf("%s within %s = %v", c.dir, c.folder, got)
		}
	}
}

func TestRulesFit(t *testing.T) {
	long := func(n int) *[]string {
		var out []string
		for i := range n {
			out = append(out, strings.Repeat("ż", 90)+string(rune('a'+i)))
		}
		return &out
	}
	title, folders := "Garden", []string{"/srv/garden"}
	c, err := Patch{Title: &title, Folders: &folders, Never: long(5), May: long(20)}.apply(Card{})
	if err != nil {
		t.Fatal(err)
	}
	got := c.rules("garden", true)
	if len(got) > maxRules || !strings.HasSuffix(got, "-- show garden)") || strings.Count(got, "- żż") < 6 {
		t.Errorf("%d bytes: %s", len(got), got)
	}
	for _, n := range *long(5) {
		if !strings.Contains(got, n) {
			t.Error("a ban was cut")
		}
	}
	if _, err := (Patch{Title: &title, Folders: &folders, Never: long(16)}).apply(Card{}); err == nil {
		t.Error("bans that do not fit into an order must be refused")
	}
}

func TestDecisions(t *testing.T) {
	t.Setenv("KOMBINAT_DATA", t.TempDir())
	as := func(who string, q request, code string) View {
		t.Helper()
		t.Setenv("KOMBINAT_ACTOR", who)
		got, err := handle(q)
		if err != nil {
			if codeOf(err) != code {
				t.Fatalf("%+v: %v, want %q", q, err, code)
			}
			return View{}
		}
		if code != "" {
			t.Fatalf("%+v passed, want %s", q, code)
		}
		v, _ := got.(map[string]any)["project"].(View)
		return v
	}
	card := func(s string) json.RawMessage { return json.RawMessage(s) }
	const agent = "module:worker"
	v := as(agent, request{Op: "set", Name: "garden", Card: card(`{"title":"Garden","folders":["/srv/garden"],"next":"dig"}`)}, "")
	if v.Live != nil || v.Next != "dig" || v.DraftBy != agent {
		t.Fatalf("%+v", v)
	}
	for _, op := range []string{"confirm", "reject", "remove"} {
		as(agent, request{Op: op, Name: "garden"}, "forbidden")
	}
	as(agent, request{Op: "set", Name: "garden", Confirm: true, Card: card(`{"about":"x"}`)}, "forbidden")
	old := v.Stamp
	v = as(agent, request{Op: "set", Name: "garden", Card: card(`{"may":["dig"]}`)}, "")
	as("web", request{Op: "confirm", Name: "garden", Stamp: old}, "conflict")
	v = as("web", request{Op: "confirm", Name: "garden", Stamp: v.Stamp}, "")
	if v.Live == nil || v.Draft != nil || len(v.Live.May) != 1 {
		t.Fatalf("%+v", v)
	}
	// the human's own edit leaves an open proposal alone
	v = as(agent, request{Op: "set", Name: "garden", Card: card(`{"about":"theirs"}`)}, "")
	v = as("web", request{Op: "set", Name: "garden", Confirm: true, Card: card(`{"title":"Yard"}`)}, "")
	if v.Live.Title != "Yard" || v.Live.About != "" || v.Draft == nil || v.Draft.About != "theirs" {
		t.Fatalf("%+v %+v", v.Live, v.Draft)
	}
	// an edit of the proposal takes its place
	v = as("web", request{Op: "set", Name: "garden", Confirm: true, Stamp: v.Stamp, Card: card(`{"about":"ours"}`)}, "")
	if v.Live.About != "ours" || v.Live.Title != "Garden" || v.Draft != nil {
		t.Fatalf("%+v", v)
	}
	// a proposal that changes nothing is none
	if v = as(agent, request{Op: "set", Name: "garden", Card: card(`{"about":"ours"}`)}, ""); v.Draft != nil {
		t.Fatalf("%+v", v.Draft)
	}
	as(agent, request{Op: "set", Name: "other", Card: card(`{"title":"O","folders":["/srv/garden"]}`)}, "conflict")
	as(agent, request{Op: "set", Name: "other", Card: card(`{"title":"O","folders":["C:\\"]}`)}, "invalid")
	as(agent, request{Op: "set", Name: "other", Card: card(`{"title":"O","folders":["/srv/o"],"exclude":["/srv/p"]}`)}, "invalid")
	as(agent, request{Op: "set", Name: "other", Card: card(`{"title":"O","folders":["/srv/o"],"rights":"all"}`)}, "invalid")
	as(agent, request{Op: "next", Name: "nobody", Text: &old}, "not_found")
}
