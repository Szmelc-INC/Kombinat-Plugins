package dc

import (
	"encoding/json"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf16"

	assets "kombinat/discord"
)

// texts is one language pack; a key it lacks falls back to English.
type texts struct{ own, en map[string]string }

func loadTexts(locale string) texts {
	read := func(l string) map[string]string {
		m := map[string]string{}
		if raw, err := assets.Files.ReadFile("locales/" + l + ".json"); err == nil {
			_ = json.Unmarshal(raw, &m)
		}
		return m
	}
	return texts{own: read(locale), en: read("en")}
}

// t returns the text of key with {name} replaced from name, value pairs.
func (x texts) t(key string, kv ...string) string {
	full := "module.discord." + key
	s, ok := x.own[full]
	if !ok {
		if s, ok = x.en[full]; !ok {
			return key
		}
	}
	pairs := make([]string, 0, len(kv))
	for i := 0; i+1 < len(kv); i += 2 {
		pairs = append(pairs, "{"+kv[i]+"}", kv[i+1])
	}
	return strings.NewReplacer(pairs...).Replace(s)
}

var secretRes = []*regexp.Regexp{
	regexp.MustCompile(`-----BEGIN [A-Z ]*PRIVATE KEY-----`),
	regexp.MustCompile(`\b(?:sk|pk|rk)-[A-Za-z0-9_-]{16,}`),
	regexp.MustCompile(`\bgh[pousr]_[A-Za-z0-9]{20,}`),
	regexp.MustCompile(`\bgithub_pat_[A-Za-z0-9_]{20,}`),
	regexp.MustCompile(`\bxox[abposr]-[A-Za-z0-9-]{10,}`),
	regexp.MustCompile(`\bAKIA[0-9A-Z]{16}\b`),
	regexp.MustCompile(`\bAIza[0-9A-Za-z_-]{30,}`),
	regexp.MustCompile(`\beyJ[A-Za-z0-9_-]{10,}\.[A-Za-z0-9_-]{10,}\.[A-Za-z0-9_-]{10,}`),
	regexp.MustCompile(`\b[A-Za-z0-9_-]{23,28}\.[A-Za-z0-9_-]{6,7}\.[A-Za-z0-9_-]{27,}`),
	regexp.MustCompile(`(?i)\b(?:password|passwd|secret|token|api[_-]?key|access[_-]?key|private[_-]?key|auth|credential)s?\b["']?[ \t]*[:=][ \t]*("[^"\n]+"|'[^'\n]+'|[^\s"']+)`),
	regexp.MustCompile(`(?i)\bbearer[ \t]+[A-Za-z0-9._~+/-]{16,}`),
}

// pathRe matches absolute Unix and Windows paths and home paths with at least one named part.
var pathRe = regexp.MustCompile(`(^|[\s"'(=:,])(~?(?:/[\w.@+-]+){2,}/?|~/[\w.@+-]+|[A-Za-z]:\\[^\s"']+|\\\\[^\s"']+)`)

func hasSecret(s string) bool {
	for _, re := range secretRes {
		if re.MatchString(s) {
			return true
		}
	}
	return false
}

// quote turns a foreign one-line text into inline code: Discord shows no
// mention, link or formatting in it. Secret shapes and paths are masked.
func quote(s string, max int) string {
	for _, re := range secretRes {
		s = re.ReplaceAllString(s, "[redacted]")
	}
	s = pathRe.ReplaceAllString(s, "$1[path]")
	s = strings.Map(func(r rune) rune {
		switch {
		case r == '`':
			return '\''
		case unicode.IsSpace(r):
			return ' '
		case !shown(r):
			return -1
		}
		return r
	}, s)
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > max {
		s = string(r[:max-1]) + "…"
	}
	if s == "" {
		s = "?"
	}
	return "`" + s + "`"
}

// clip cuts s to at most max bytes, at a whole character.
func clip(s string, max int) string {
	if len(s) <= max {
		return s
	}
	return strings.ToValidUTF8(s[:max], "") + "…"
}

// shown reports whether a reader sees r: nothing invisible, nothing that reorders text.
func shown(r rune) bool {
	switch r {
	case 0x034f, 0x115f, 0x1160, 0x17b4, 0x17b5, 0x2800, 0x3164, 0xffa0, unicode.ReplacementChar:
		return false
	}
	return unicode.IsPrint(r) && !unicode.Is(unicode.Variation_Selector, r)
}

// exact reports whether s can stand in a code block exactly as it is.
func exact(s string) bool {
	if strings.Contains(s, "```") {
		return false
	}
	for _, r := range s {
		if r != '\n' && r != '\t' && !shown(r) {
			return false
		}
	}
	return true
}

func block(s string) string { return "```text\n" + s + "\n```" }

// size counts characters the way Discord's limits do at worst (UTF-16 units).
func size(s string) int { return len(utf16.Encode([]rune(s))) }
