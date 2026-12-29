package as

import (
	"encoding/json"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	assets "kombinat/assistant"
)

var packs = map[string]map[string]string{"en": readPack("en"), "pl": readPack("pl")}

func readPack(locale string) map[string]string {
	m := map[string]string{}
	if raw, err := assets.Files.ReadFile("locales/" + locale + ".json"); err == nil {
		_ = json.Unmarshal(raw, &m)
	}
	return m
}

// tr is the text of key in a locale, with {name} replaced from name, value pairs.
func tr(locale, key string, kv ...string) string {
	full := "module.assistant." + key
	s, ok := packs[locale][full]
	if !ok {
		if s, ok = packs["en"][full]; !ok {
			return key
		}
	}
	var pairs []string
	for i := 0; i+1 < len(kv); i += 2 {
		pairs = append(pairs, "{"+kv[i]+"}", kv[i+1])
	}
	return strings.NewReplacer(pairs...).Replace(s)
}

const masked = "[redacted]"

var secretRes = []*regexp.Regexp{
	regexp.MustCompile(`-----BEGIN [A-Z ]*PRIVATE KEY-----[\s\S]*?(?:-----END [A-Z ]*PRIVATE KEY-----|$)`),
	regexp.MustCompile(`\b(?:sk|pk|rk)-[A-Za-z0-9_-]{16,}`),
	regexp.MustCompile(`\bgh[pousr]_[A-Za-z0-9]{20,}`),
	regexp.MustCompile(`\bgithub_pat_[A-Za-z0-9_]{20,}`),
	regexp.MustCompile(`\bxox[abposr]-[A-Za-z0-9-]{10,}`),
	regexp.MustCompile(`\bAKIA[0-9A-Z]{16}\b`),
	regexp.MustCompile(`\bAIza[0-9A-Za-z_-]{30,}`),
	regexp.MustCompile(`\beyJ[A-Za-z0-9_-]{10,}\.[A-Za-z0-9_-]{10,}\.[A-Za-z0-9_-]{10,}`),
	regexp.MustCompile(`\b[A-Za-z0-9_-]{23,28}\.[A-Za-z0-9_-]{6,7}\.[A-Za-z0-9_-]{27,}`),
	regexp.MustCompile(`(?i)\bbearer[ \t]+[A-Za-z0-9._~+/-]{16,}`),
	regexp.MustCompile(`://[^\s/@:]+:[^\s/@]+@`),
}

var assignRe = regexp.MustCompile(`(?i)\b((?:password|passwd|secret|token|api[_-]?key|access[_-]?key|private[_-]?key|auth|credential|hasło|haslo)s?["']?[ \t]*[:=][ \t]*)("[^"\n]*"|'[^'\n]*'|[^\s"']+)`)

// mask hides what looks like a secret. It knows common shapes, not every secret.
func (c *Config) mask(s string) string {
	for _, re := range secretRes {
		s = re.ReplaceAllString(s, masked)
	}
	s = assignRe.ReplaceAllString(s, "${1}"+masked)
	for _, re := range c.masks {
		s = re.ReplaceAllString(s, masked)
	}
	return s
}

// printable drops control, invisible and bidirectional characters; tabs and line breaks stay.
func printable(s string) string {
	return strings.Map(func(r rune) rune {
		switch {
		case r == '\n' || r == '\t':
			return r
		case r == utf8.RuneError || unicode.IsControl(r) || unicode.Is(unicode.Cf, r) && r != 0x200d:
			return -1
		}
		return r
	}, strings.ToValidUTF8(strings.ReplaceAll(s, "\r\n", "\n"), ""))
}

// clip is the first max bytes of s, never half a character.
func clip(s string, max int) string {
	if len(s) <= max {
		return s
	}
	for max > 0 && !utf8.RuneStart(s[max]) {
		max--
	}
	return strings.TrimSpace(s[:max]) + "…"
}

// text is a foreign text, masked before it is cut: half a secret has no shape.
func (c *Config) text(s string, max int) string {
	return clip(strings.TrimSpace(c.mask(printable(s))), max)
}

// line is text on one line.
func (c *Config) line(s string, max int) string {
	return clip(strings.Join(strings.Fields(c.mask(printable(s))), " "), max)
}

// openRe is a value in quotes that has not ended yet, see assignRe.
var openRe = regexp.MustCompile(`[:=][ \t]*(?:"[^"]*|'[^']*)$`)

var (
	fenceRe  = regexp.MustCompile("(?s)```.*?(?:```|$)")
	linkRe   = regexp.MustCompile(`!?\[([^\]\n]*)\]\([^)\n]*\)`)
	urlRe    = regexp.MustCompile(`https?://\S+`)
	markRe   = regexp.MustCompile("[*_`#>|~<]+")
	bulletRe = regexp.MustCompile(`(?m)^\s*(?:[-+•]|\d+[.)])\s+`)
)

// speakable is s without markup and in at most max bytes, ending with a whole sentence where it can.
func speakable(s string, max int) string {
	s = fenceRe.ReplaceAllString(s, " ")
	s = linkRe.ReplaceAllString(s, "$1")
	s = urlRe.ReplaceAllString(s, " ")
	s = bulletRe.ReplaceAllString(s, "")
	s = markRe.ReplaceAllString(s, " ")
	s = strings.Join(strings.Fields(s), " ")
	if len(s) <= max {
		return s
	}
	s = strings.TrimSuffix(clip(s, max), "…")
	if i := strings.LastIndexAny(s, ".!?"); i > max/3 {
		return s[:i+1]
	}
	return s + "…"
}
