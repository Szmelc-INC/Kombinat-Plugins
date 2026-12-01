package base

import (
	"bytes"
	"os"
	"reflect"
	"strings"
	"testing"
)

func TestClean(t *testing.T) {
	for in, want := range map[string]string{
		"plain ąę":    "plain ąę",
		"a\x1b[31mb":  "a·[31mb",
		"a\tb\r\nc":   "a    b\nc",
		"x‮y​":        "x·y·",
		"bad\xff":     "bad�",
		"csi\u009b2J": "csi·2J",
	} {
		if got := Clean(in); got != want {
			t.Errorf("Clean(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestSplit(t *testing.T) {
	for in, want := range map[string][]string{
		`run x "a b" 'c d'`: {"run", "x", "a b", "c d"},
		`a "" b`:            {"a", "", "b"},
		`it's`:              {"its"},
		``:                  nil,
	} {
		if got := Split(in); !reflect.DeepEqual(got, want) {
			t.Errorf("Split(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestConfig(t *testing.T) {
	c, err := ParseConfig([]byte(`{"ui":{"locale":"pl"}}`))
	if err != nil || c.UI.Locale != "pl" || c.UI.LogLimit != 300 {
		t.Fatalf("merge: %+v %v", c, err)
	}
	for _, bad := range []string{`{"ui":{"locale":"de"}}`, `{"ui":{"log_limit":1}}`, `{"colors":{"accent":"red"}}`, `{"ui":{"start_place":"x"}}`, `[]`} {
		if _, err := ParseConfig([]byte(bad)); err == nil {
			t.Errorf("%s passed", bad)
		}
	}
}

func TestPathSafe(t *testing.T) {
	if got := pathSafe("../a/B%2f-1"); got != "a2f-1" {
		t.Fatal(got)
	}
}

func TestUsage(t *testing.T) {
	for _, args := range [][]string{{"nope"}, {"open", "mars"}, {"open", "a", "b"}, {"--lang", "de"}, {"snapshot", "--width", "3"}, {"completion"}, {"--what"}, {"--root"}} {
		var out, errOut bytes.Buffer
		if code := Main(args, nil, &out, &errOut); code != BadUsage {
			t.Errorf("%v exited %d", args, code)
		}
	}
	for _, args := range [][]string{{"help"}, {"help", "open"}, {"--help"}, {"snapshot", "-h"}, {"version", "--json"}, {"keys", "--lang", "pl"}} {
		var out, errOut bytes.Buffer
		if code := Main(args, nil, &out, &errOut); code != OK || out.Len() == 0 {
			t.Errorf("%v exited %d: %s", args, code, errOut.String())
		}
	}
}

// Every key row has a text in both languages, and the installed completions match the generator.
func TestGenerated(t *testing.T) {
	for _, l := range []string{"en", "pl"} {
		for _, k := range Keys(LoadTexts(l)) {
			if strings.HasPrefix(k[1], "key.") {
				t.Errorf("%s: no text for %s", l, k[1])
			}
		}
	}
	for shell, file := range map[string]string{"bash": "kombinat-tui.bash", "zsh": "_kombinat-tui", "fish": "kombinat-tui.fish"} {
		b, err := os.ReadFile("../../completions/" + file)
		if err != nil || string(b) != Completion(shell) {
			t.Errorf("completions/%s drifted (MODULE.md, Setup)", file)
		}
	}
}
