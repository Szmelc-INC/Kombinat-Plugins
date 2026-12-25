package sk

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Problem is one thing wrong with a skill, with a code from the list in MODULE.md.
type Problem struct {
	Code    string `json:"code"`
	Line    int    `json:"line,omitempty"`
	Message string `json:"message"`
}

const (
	maxName        = 64
	maxDescription = 1024
	maxProblems    = 20
)

var (
	keyLine   = regexp.MustCompile(`^([A-Za-z0-9_.-]+):(?:[ \t]+(.*))?$`)
	block     = regexp.MustCompile(`^[>|][-+0-9]{0,2}(?:[ \t]+#.*)?$`)
	skillName = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)
)

// front reads name and description from the frontmatter of a SKILL.md. It
// knows the part of YAML that skills use and is no YAML parser: whatever it
// does not understand becomes a problem, never an error.
func front(text string) (name, description string, problems []Problem) {
	// A hostile file can have a problem on every line; the answer has room for a few.
	unsaid := 0
	defer func() {
		if unsaid > 0 {
			problems = append(problems, Problem{Code: "yaml", Message: fmt.Sprintf("and %d more lines like these", unsaid)})
		}
	}()
	bad := func(code string, line int, format string, a ...any) {
		if code == "yaml" && len(problems) >= maxProblems {
			unsaid++
			return
		}
		problems = append(problems, Problem{code, line, fmt.Sprintf(format, a...)})
	}
	lines := strings.Split(strings.TrimPrefix(text, "\ufeff"), "\n")
	for i := range lines {
		lines[i] = strings.TrimRight(lines[i], " \t\r")
	}
	if lines[0] != "---" {
		bad("frontmatter_missing", 1, "the file does not begin with a --- line")
		return
	}
	end := 1
	for end < len(lines) && lines[end] != "---" {
		end++
	}
	if end == len(lines) {
		bad("frontmatter_open", 1, "no --- line closes the frontmatter")
		return
	}
	seen := map[string]bool{}
	for i := 1; i < end; {
		at := i + 1 // line number for the human
		l := lines[i]
		i++
		if l == "" || l[0] == '#' {
			continue
		}
		m := keyLine.FindStringSubmatch(l)
		if m == nil {
			bad("yaml", at, "not a \"key: value\" line")
			continue
		}
		// What belongs to the key: indented lines, blank ones, and list items.
		var more []string
		for ; i < end; i++ {
			if n := lines[i]; n != "" && n[0] != ' ' && n[0] != '\t' && !(m[2] == "" && (n == "-" || strings.HasPrefix(n, "- "))) {
				break
			}
			more = append(more, lines[i])
		}
		if seen[m[1]] {
			bad("yaml", at, "%s is given twice", cut(m[1], maxName))
			continue
		}
		seen[m[1]] = true
		if m[1] != "name" && m[1] != "description" {
			continue
		}
		value, why := scalar(m[2], strings.Join(more, " "))
		if why != "" {
			bad("yaml", at, "%s: %s", m[1], why)
		}
		if m[1] == "name" {
			name = oneLine(value)
		} else {
			description = oneLine(value)
		}
	}
	if name == "" {
		bad("name_missing", 0, "the frontmatter has no name")
	} else if len(name) > maxName || !skillName.MatchString(name) {
		bad("name_invalid", 0, "the name is not made of at most %d small letters, digits and single hyphens", maxName)
	}
	if description == "" {
		bad("description_missing", 0, "the frontmatter has no description")
	} else if n := utf8.RuneCountInString(description); n > maxDescription {
		bad("description_long", 0, "the description has %d characters, more than %d", n, maxDescription)
	}
	return cut(name, 2*maxName), cut(description, maxDescription), problems
}

// scalar is the text of one value and what a strict YAML reader would say
// against it. The text is the best guess either way.
func scalar(first, more string) (value, why string) {
	first = strings.TrimSpace(first)
	if block.MatchString(first) {
		return more, ""
	}
	all := strings.Join(strings.Fields(first+" "+more), " ")
	if all == "" {
		return "", ""
	}
	switch all[0] {
	case '"':
		for i := 1; i < len(all); i++ {
			if all[i] == '\\' {
				i++
			} else if all[i] == '"' {
				var s string
				quoted := all[:i+1]
				if json.Unmarshal([]byte(quoted), &s) != nil {
					var err error
					if s, err = strconv.Unquote(quoted); err != nil {
						return all[1:i], "an escape in the quoted text is not known"
					}
				}
				return s, after(all[i+1:])
			}
		}
		return all[1:], "the quote is never closed"
	case '\'':
		for i := 1; i < len(all); i++ {
			if all[i] != '\'' {
				continue
			}
			if i+1 < len(all) && all[i+1] == '\'' {
				i++
				continue
			}
			return strings.ReplaceAll(all[1:i], "''", "'"), after(all[i+1:])
		}
		return all[1:], "the quote is never closed"
	case '#':
		return "", ""
	case '[', '{':
		return "", "a list or a table where text belongs"
	case '&', '*', '!', '|', '>', '%', '@', '`', ']', '}', ',':
		return all, "text that begins with " + all[:1] + " needs quotes"
	}
	if strings.HasPrefix(all, "- ") || strings.HasPrefix(all, "? ") {
		return "", "a list where text belongs"
	}
	if i := strings.Index(all, " #"); i >= 0 {
		all = all[:i]
	}
	if strings.Contains(all, ": ") || strings.HasSuffix(all, ":") {
		return all, "text with a colon and a space needs quotes"
	}
	return all, ""
}

func after(rest string) string {
	if rest == "" || strings.HasPrefix(rest, " #") {
		return ""
	}
	return "text follows the closing quote"
}

// oneLine drops control and bidirectional characters, so no skill can move a
// terminal's cursor or reorder a line of the list, and folds white space.
// Only names and descriptions go through it; the text of a skill never does.
func oneLine(s string) string {
	s = strings.Map(func(r rune) rune {
		if unicode.IsSpace(r) {
			return ' '
		}
		if unicode.IsControl(r) || r == utf8.RuneError || r == 0x200E || r == 0x200F || (r >= 0x202A && r <= 0x202E) || (r >= 0x2066 && r <= 0x2069) {
			return -1
		}
		return r
	}, s)
	return strings.Join(strings.Fields(s), " ")
}

func cut(s string, max int) string {
	if r := []rune(s); len(r) > max {
		return string(r[:max-1]) + "…"
	}
	return s
}
