package co

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

// clean keeps what a person can see. Control characters could drive a
// terminal, direction marks can reorder a line, and invisible characters can
// carry words that only a program reads.
func clean(s string) string {
	s = strings.ReplaceAll(strings.ToValidUTF8(s, "\uFFFD"), "\r\n", "\n")
	return strings.TrimSpace(strings.Map(func(r rune) rune {
		switch {
		case r == '\n' || r == '\t' || r == '\u200c' || r == '\u200d': // the last two join letters and emoji
			return r
		case r == '\r' || r == '\u2028' || r == '\u2029':
			return '\n'
		case r >= 0xE0000 || unicode.In(r, unicode.Cc, unicode.Cf, unicode.Co):
			return -1
		}
		return r
	}, s))
}

// oneLine is clean text on a single line.
func oneLine(s string) string { return strings.Join(strings.Fields(clean(s)), " ") }

func cut(s string, runes int) string {
	if utf8.RuneCountInString(s) <= runes {
		return s
	}
	return string([]rune(s)[:runes]) + "…"
}
