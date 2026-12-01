package base

import (
	"encoding/json"
	"strings"
	"unicode"
	"unicode/utf8"

	assets "kombinat/interfaces-tui"
)

// Texts is one language over English.
type Texts map[string]string

// LoadTexts reads the embedded packs.
func LoadTexts(locale string) Texts {
	t := Texts{}
	for _, l := range []string{"en", locale} {
		if b, err := assets.Files.ReadFile("locales/" + l + ".json"); err == nil {
			_ = json.Unmarshal(b, &t)
		}
	}
	return t
}

// T looks one text up; vars are name, value pairs for {name}.
func (t Texts) T(key string, vars ...string) string {
	s, ok := t["module."+Name+"."+key]
	if !ok {
		return key
	}
	for i := 0; i+1 < len(vars); i += 2 {
		s = strings.ReplaceAll(s, "{"+vars[i]+"}", vars[i+1])
	}
	return s
}

// Clean makes untrusted text safe for a terminal: event text, module output and docs must never
// move the cursor, set colors or reorder letters. Newlines stay, tabs become spaces.
func Clean(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); {
		r, n := utf8.DecodeRuneInString(s[i:])
		switch {
		case r == utf8.RuneError && n == 1:
			b.WriteRune('�')
		case r == '\n':
			b.WriteByte('\n')
		case r == '\t':
			b.WriteString("    ")
		case r == '\r':
		case unicode.IsControl(r), unicode.Is(unicode.Cf, r), r == ' ', r == ' ':
			b.WriteRune('·')
		default:
			b.WriteRune(r)
		}
		i += n
	}
	return b.String()
}

// Line is Clean on one line.
func Line(s string) string {
	return strings.Join(strings.Fields(Clean(s)), " ")
}

// Split cuts a command line into words; single and double quotes group, backslash is literal.
func Split(s string) []string {
	var out []string
	var cur strings.Builder
	var quote rune
	open := false
	for _, r := range s {
		switch {
		case quote != 0 && r == quote:
			quote = 0
		case quote == 0 && (r == '"' || r == '\''):
			quote, open = r, true
		case quote == 0 && unicode.IsSpace(r):
			if open || cur.Len() > 0 {
				out = append(out, cur.String())
				cur.Reset()
				open = false
			}
		default:
			cur.WriteRune(r)
		}
	}
	if open || cur.Len() > 0 {
		out = append(out, cur.String())
	}
	return out
}
