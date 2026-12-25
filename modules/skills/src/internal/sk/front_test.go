package sk

import (
	"strings"
	"testing"
)

func TestFront(t *testing.T) {
	long := strings.Repeat("ż", maxDescription+1)
	for _, c := range []struct{ what, in, name, description, codes string }{
		{"plain", "---\nname: a-b\ndescription: Does it.\nlicense: MIT\n---\n# x", "a-b", "Does it.", ""},
		{"bom, crlf, comment", "\ufeff---\r\n# c\r\nname: a # why\r\ndescription: d\r\n---\r\n", "a", "d", ""},
		{"folded", "---\nname: a\ndescription: >-\n  one: two\n\n  three\nmetadata:\n  x: y\n---", "a", "one: two three", ""},
		{"continued", "---\nname: a\ndescription: one\n  two\nallowed-tools:\n- x\n- y\n---", "a", "one two", ""},
		{"double quotes", "---\nname: a\ndescription: \"one: \\\"two\\\" \\u017c\" # c\n---", "a", "one: \"two\" ż", ""},
		{"single quotes", "---\nname: 'a'\ndescription: 'it''s: so'\n---", "a", "it's: so", ""},
		{"colon", "---\nname: a\ndescription: Use when: x\n---", "a", "Use when: x", "yaml"},
		{"open quote", "---\nname: a\ndescription: \"x\n---", "a", "x", "yaml"},
		{"list as text", "---\nname: a\ndescription: [x, y]\n---", "a", "", "yaml description_missing"},
		{"twice", "---\nname: a\nname: b\ndescription: d\n---", "a", "d", "yaml"},
		{"odd line", "---\nname: a\nwhat is this\ndescription: d\n---", "a", "d", "yaml"},
		{"empty", "", "", "", "frontmatter_missing"},
		{"none", "# Title\n", "", "", "frontmatter_missing"},
		{"open", "---\nname: a\n", "", "", "frontmatter_open"},
		{"nothing in it", "---\n---\n", "", "", "name_missing description_missing"},
		{"bad name", "---\nname: A b\ndescription: d\n---", "A b", "d", "name_invalid"},
		{"control characters", "---\nname: a\ndescription: \"x\\u001b[31my\u202ez\"\n---", "a", "x[31myz", ""},
		{"long", "---\nname: a\ndescription: " + long + "\n---", "a", strings.Repeat("ż", maxDescription-1) + "…", "description_long"},
	} {
		name, description, problems := front(c.in)
		var codes []string
		for _, p := range problems {
			codes = append(codes, p.Code)
		}
		if got := strings.Join(codes, " "); name != c.name || description != c.description || got != c.codes {
			t.Errorf("%s: name %q, description %q, problems %q %v", c.what, name, description, got, problems)
		}
	}
}

func FuzzFront(f *testing.F) {
	f.Add("---\nname: \"\\\ndescription: '\n---")
	f.Fuzz(func(t *testing.T, s string) { front(s) })
}
