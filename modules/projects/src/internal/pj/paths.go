package pj

import (
	"path/filepath"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

var (
	driveRe = regexp.MustCompile(`^([A-Za-z]):/(.*)$`)
	wslRe   = regexp.MustCompile(`(?i)^//wsl(?:\.localhost|\$)/[^/]+(/.*)?$`)
	mountRe = regexp.MustCompile(`^/mnt/([A-Za-z])(/.*)?$`)
)

// localPath brings the spellings of one place to one form: C:\x and C:/x are
// /mnt/c/x, \\wsl.localhost\NAME\x is /x.
func localPath(s string) (string, error) {
	p := strings.TrimSpace(s)
	if strings.ContainsFunc(p, func(r rune) bool { return unicode.IsControl(r) || r == utf8.RuneError || bidi(r) }) {
		return "", fail("invalid", "a path must not hold control characters")
	}
	if w := strings.ReplaceAll(p, `\`, "/"); driveRe.MatchString(w) || strings.HasPrefix(p, `\\`) || wslRe.MatchString(w) {
		p = w
	}
	if m := driveRe.FindStringSubmatch(p); m != nil {
		p = "/mnt/" + m[1] + "/" + m[2]
	} else if m := wslRe.FindStringSubmatch(p); m != nil {
		p = "/" + m[1]
	} else if strings.HasPrefix(p, "//") {
		return "", fail("invalid", "%q is on another machine", line(s, 200))
	}
	if !strings.HasPrefix(p, "/") {
		return "", fail("invalid", "%q is not an absolute path", line(s, 200))
	}
	if len(p) > 1000 {
		return "", fail("invalid", "a path has at most 1000 bytes")
	}
	p = filepath.Clean(p)
	if m := mountRe.FindStringSubmatch(p); m != nil {
		p = "/mnt/" + strings.ToLower(m[1]) + m[2]
	}
	return p, nil
}

// windowsPath is the Windows spelling of a folder on a Windows drive, else "".
func windowsPath(p string) string {
	m := mountRe.FindStringSubmatch(p)
	if m == nil {
		return ""
	}
	return strings.ToUpper(m[1]) + `:\` + strings.ReplaceAll(strings.TrimPrefix(m[2], "/"), "/", `\`)
}

// bothPaths names a place for agents on either side of WSL.
func bothPaths(p string) string {
	if w := windowsPath(p); w != "" {
		return p + " (" + w + ")"
	}
	return p
}

// wholeDisk reports a folder that would take in everything.
func wholeDisk(p string) bool {
	return p == "/" || p == "/mnt" || p == "/home" || mountRe.MatchString(p) && len(p) == len("/mnt/c")
}

// key is a path as it is compared: Windows drives do not tell capitals apart.
func key(p string) string {
	if mountRe.MatchString(p) {
		return strings.ToLower(p)
	}
	return p
}

// resolve follows links as far as the path exists.
func resolve(p string) string {
	rest := ""
	for at := p; ; at = filepath.Dir(at) {
		if real, err := filepath.EvalSymlinks(at); err == nil {
			return filepath.Join(real, rest)
		}
		if at == "/" {
			return p
		}
		rest = filepath.Join(filepath.Base(at), rest)
	}
}

// place is one folder under each name it has.
type place []string

func placeAt(p string) place {
	if real := key(resolve(p)); real != key(p) {
		return place{key(p), real}
	}
	return place{key(p)}
}

// within is the length of the longest name of folder that holds p, 0 for none.
func (p place) within(folder place) int {
	best := 0
	for _, f := range folder {
		for _, d := range p {
			if d == f || strings.HasPrefix(d, strings.TrimSuffix(f, "/")+"/") {
				best = max(best, len(f))
			}
		}
	}
	return best
}

func bidi(r rune) bool { return r >= 0x202A && r <= 0x202E || r >= 0x2066 && r <= 0x2069 }

// line is s on one line without characters that move a cursor or reorder text,
// shortened to max bytes; 0 = whole.
func line(s string, max int) string {
	s = strings.Map(func(r rune) rune {
		switch {
		case unicode.IsSpace(r):
			return ' '
		case unicode.IsControl(r), bidi(r), r == utf8.RuneError:
			return -1
		}
		return r
	}, s)
	s = strings.Join(strings.Fields(s), " ")
	if max == 0 || len(s) <= max {
		return s
	}
	for max > 0 && !utf8.RuneStart(s[max]) {
		max--
	}
	return strings.TrimSpace(s[:max]) + "…"
}
