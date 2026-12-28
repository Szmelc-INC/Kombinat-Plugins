package ses

import (
	"os"
	"path/filepath"
	"regexp"
	"runtime"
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
	`\bAKIA[0-9A-Z]{16}\b`,
	`\bxox[abprs]-[A-Za-z0-9-]{10,}`,
	`\bAIza[0-9A-Za-z_-]{30,}`,
	`\bAQ\.[0-9A-Za-z_-]{30,}`,
	`\beyJ[A-Za-z0-9_-]{10,}\.[A-Za-z0-9_-]{10,}\.[A-Za-z0-9_-]{10,}`,
}, "|"))

// secretFields are NAME=VALUE and "name": "value" pairs with a telling name.
var secretFields = regexp.MustCompile(`(?i)([A-Z0-9_-]*(?:password|passwd|secret|api[_-]?key|access[_-]?token|auth[_-]?token)["']?\s*[:=]\s*["']?)([^\s"',;]{8,})`)
var bearer = regexp.MustCompile(`(?i)(\bbearer\s+)([A-Za-z0-9._~+/=-]{16,})`)

const masked = "[redacted]"

func redact(s string) string {
	s = secretShapes.ReplaceAllString(s, masked)
	s = bearer.ReplaceAllString(s, "${1}"+masked)
	return secretFields.ReplaceAllString(s, "${1}"+masked)
}

// printable drops control and bidirectional characters, so no conversation can
// move a terminal's cursor or reorder a line. Tabs and line breaks stay.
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

// cut masks secrets first, so shortening cannot leave half of one behind.
func cut(s string, max int) (text string, whole int) {
	s = redact(printable(s))
	whole = utf8.RuneCountInString(s)
	if whole <= max {
		return s, whole
	}
	return string([]rune(s)[:max]), whole
}

// line is one line for a list.
func line(s string, max int) string {
	s = strings.Join(strings.Fields(printable(s)), " ")
	short, whole := cut(s, max)
	if whole > max {
		return strings.TrimSpace(short) + "…"
	}
	return short
}

// withLocal fills in LocalDir, asking the disk once per directory.
func withLocal(ss []Session) []Session {
	seen := map[string]string{}
	for i := range ss {
		key := ss[i].Host + "\x00" + ss[i].Dir
		dir, ok := seen[key]
		if !ok {
			dir = localDir(ss[i].Host, ss[i].Dir, "/mnt")
			seen[key] = dir
		}
		ss[i].LocalDir = dir
	}
	return ss
}

// localDir is a session's directory as programs here reach it: a Linux path
// as it is, a Windows path X:\a\b under WSL as MOUNT/x/a/b. "" when the
// directory is not there, or this is no Linux.
func localDir(host, dir, mount string) string {
	if runtime.GOOS != "linux" || dir == "" {
		return ""
	}
	p := dir
	if host == "windows" {
		c := dir[0] | 0x20
		if len(dir) < 3 || c < 'a' || c > 'z' || dir[1] != ':' || (dir[2] != '\\' && dir[2] != '/') {
			return ""
		}
		p = mount + "/" + string(c) + "/" + strings.ReplaceAll(strings.TrimLeft(dir[2:], `\/`), `\`, "/")
	}
	p = filepath.Clean(p)
	if !filepath.IsAbs(p) {
		return ""
	}
	if st, err := os.Stat(p); err != nil || !st.IsDir() {
		return ""
	}
	return p
}
