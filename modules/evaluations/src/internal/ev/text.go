package ev

import (
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

// secretShapes are texts that look like credentials, whatever surrounds them.
var secretShapes = regexp.MustCompile(strings.Join([]string{
	`-----BEGIN [A-Z ]*PRIVATE KEY-----[\s\S]*?(?:-----END [A-Z ]*PRIVATE KEY-----|$)`,
	`\bsk-[A-Za-z0-9_-]{16,}`,
	`\bgh[pousr]_[A-Za-z0-9]{20,}`,
	`\bgithub_pat_[A-Za-z0-9_]{20,}`,
	`\bglpat-[A-Za-z0-9_-]{16,}`,
	`\b(?:hf|npm)_[A-Za-z0-9]{20,}`,
	`\bAKIA[0-9A-Z]{16}\b`,
	`\bxox[abprs]-[A-Za-z0-9-]{10,}`,
	`\bAIza[0-9A-Za-z_-]{30,}`,
	`\bAQ\.[0-9A-Za-z_-]{30,}`,
	`\beyJ[A-Za-z0-9_-]{10,}\.[A-Za-z0-9_-]{10,}\.[A-Za-z0-9_-]{10,}`,
}, "|"))

// secretFields are NAME=VALUE and "name": "value" pairs with a telling name.
var secretFields = regexp.MustCompile(`(?i)([A-Z0-9_-]*(?:password|passwd|secret|token|api[_-]?key|access[_-]?key|private[_-]?key)["']?\s*[:=]\s*["']?)([^\s"',;]{8,})`)
var bearer = regexp.MustCompile(`(?i)(\b(?:bearer|basic)\s+)([A-Za-z0-9._~+/=-]{16,})`)
var inURL = regexp.MustCompile(`(://[^/\s:@]*:)([^@\s/]+)(@)`)

// longWord is a long run without a break; mixed() keeps names and hashes out.
var longWord = regexp.MustCompile(`[A-Za-z0-9_-]{32,}`)

const masked = "[redacted]"

// mixed says that a word has upper case, lower case and digits, as random tokens do.
func mixed(s string) bool {
	return strings.ContainsFunc(s, func(r rune) bool { return r >= '0' && r <= '9' }) &&
		strings.ContainsFunc(s, func(r rune) bool { return r >= 'a' && r <= 'z' }) &&
		strings.ContainsFunc(s, func(r rune) bool { return r >= 'A' && r <= 'Z' })
}

// redact masks what looks like a credential. It cleans first, so an invisible
// character inside a token cannot hide it.
func (c Config) redact(s string) string {
	s = printable(s)
	s = secretShapes.ReplaceAllString(s, masked)
	s = bearer.ReplaceAllString(s, "${1}"+masked)
	s = inURL.ReplaceAllString(s, "${1}"+masked+"${3}")
	s = secretFields.ReplaceAllString(s, "${1}"+masked)
	s = longWord.ReplaceAllStringFunc(s, func(w string) string {
		if mixed(w) {
			return masked
		}
		return w
	})
	for _, re := range c.extra {
		s = re.ReplaceAllString(s, masked)
	}
	return s
}

// printable drops control, format and bidirectional characters. Tabs and line breaks stay.
func printable(s string) string {
	return strings.Map(func(r rune) rune {
		if r == '\n' || r == '\t' {
			return r
		}
		if unicode.IsControl(r) || r == utf8.RuneError || unicode.Is(unicode.Cf, r) {
			return -1
		}
		return r
	}, strings.ToValidUTF8(s, ""))
}

// head is the longest beginning of s within max bytes that breaks no character.
func head(s string, max int) string {
	if len(s) <= max {
		return s
	}
	for max > 0 && !utf8.RuneStart(s[max]) {
		max--
	}
	return s[:max]
}

func tail(s string, max int) string {
	if len(s) <= max {
		return s
	}
	i := len(s) - max
	for i < len(s) && !utf8.RuneStart(s[i]) {
		i++
	}
	return s[i:]
}

const cutMark = "\n[… cut …]\n"

// middle keeps the beginning and the end within max bytes; a report stands at the end.
func middle(s string, max int) string {
	if len(s) <= max {
		return s
	}
	room := max - len(cutMark)
	if room < 20 {
		return head(s, max)
	}
	return head(s, room*3/5) + cutMark + tail(s, room*2/5)
}

// line is one redacted line of at most max bytes.
func (c Config) line(s string, max int) string {
	s = strings.Join(strings.Fields(c.redact(s)), " ")
	if len(s) <= max {
		return s
	}
	return strings.TrimSpace(head(s, max-3)) + "…"
}
