package ak

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

// printable drops control and bidirectional characters, so no answer can move
// a terminal's cursor or reorder a line. Tabs and line breaks stay.
func printable(s string) string {
	return strings.Map(func(r rune) rune {
		if r == '\n' || r == '\t' {
			return r
		}
		if unicode.IsControl(r) || r == utf8.RuneError || (r >= 0x202A && r <= 0x202E) || (r >= 0x2066 && r <= 0x2069) {
			return -1
		}
		return r
	}, strings.ToValidUTF8(s, ""))
}

// head is the first max bytes of s, never half a character.
func head(s string, max int) (string, bool) {
	if len(s) <= max {
		return s, false
	}
	for max > 0 && !utf8.RuneStart(s[max]) {
		max--
	}
	return s[:max], true
}

// line is s on one line, shortened.
func line(s string, max int) string {
	short, cut := head(strings.Join(strings.Fields(printable(s)), " "), max)
	if cut {
		return strings.TrimSpace(short) + "…"
	}
	return short
}
