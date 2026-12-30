package rv

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

// printable drops control and bidirectional characters, so no text can move a
// terminal's cursor or reorder a line. Tabs and line breaks stay.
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

// line is s on one line, shortened to max bytes.
func line(s string, max int) string {
	s = strings.Join(strings.Fields(printable(s)), " ")
	if len(s) <= max {
		return s
	}
	for max > 0 && !utf8.RuneStart(s[max]) {
		max--
	}
	return strings.TrimSpace(s[:max]) + "…"
}

// lines cleans a list of short sentences and drops the empty ones.
func lines(what string, all []string) ([]string, error) {
	out := []string{}
	for _, s := range all {
		if s = line(s, 300); s != "" {
			out = append(out, s)
		}
	}
	if len(out) > 30 {
		return nil, fail("invalid", "%s holds at most 30 lines", what)
	}
	return out, nil
}

// block keeps a longer text whole or refuses it: a human's note is never cut.
func block(what, s string, max int) (string, error) {
	s = strings.TrimSpace(printable(s))
	if len(s) > max {
		return "", fail("invalid", "%s is %d bytes long; %d is the most", what, len(s), max)
	}
	return s, nil
}
