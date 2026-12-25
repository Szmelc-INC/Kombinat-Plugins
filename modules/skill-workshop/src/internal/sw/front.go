package sw

import (
	"bytes"
	"encoding/json"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	maxName  = 64
	maxSkill = 200000 // bytes of one SKILL.md
)

var (
	keyLine   = regexp.MustCompile(`^([A-Za-z0-9_.-]+):(?:[ \t]+(.*))?$`)
	blockMark = regexp.MustCompile(`^[>|][-+0-9]{0,2}(?:[ \t]+#.*)?$`)
	skillName = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)
	// Folders the agent keeps for itself, and names Windows gives to devices.
	reserved = regexp.MustCompile(`^(synced|con|nul|aux|prn|com[0-9]|lpt[0-9])$`)
)

// front is what the frontmatter of a SKILL.md says. The reader knows the part
// of YAML that skills use and is no YAML parser: why says that it is no skill
// at all, note what a strict reader would refuse, next to the best guess at
// the text.
type front struct {
	name, desc     string
	nameAt, descAt [2]int // the lines of each key: from, up to
	why, note      string
}

func parseFront(text string) (f front) {
	bad := func(s string) {
		if f.why == "" {
			f.why = s
		}
	}
	odd := func(s string) {
		if f.note == "" {
			f.note = s
		}
	}
	lines := strings.Split(strings.TrimPrefix(text, "\ufeff"), "\n")
	for i := range lines {
		lines[i] = strings.TrimRight(lines[i], " \t\r")
	}
	if lines[0] != "---" {
		bad("the file does not begin with a --- line")
		return
	}
	end := 1
	for end < len(lines) && lines[end] != "---" {
		end++
	}
	if end == len(lines) {
		bad("no --- line closes the frontmatter")
		return
	}
	for i := 1; i < end; {
		from, l := i, lines[i]
		i++
		if l == "" || l[0] == '#' {
			continue
		}
		m := keyLine.FindStringSubmatch(l)
		if m == nil {
			odd("the frontmatter has a line that is not \"key: value\"")
			continue
		}
		// What belongs to the key: indented lines, blank ones, and list items.
		var more []string
		for ; i < end; i++ {
			if n := lines[i]; n != "" && n[0] != ' ' && n[0] != '\t' && !(m[2] == "" && strings.HasPrefix(n, "-")) {
				break
			}
			more = append(more, lines[i])
		}
		if m[1] != "name" && m[1] != "description" {
			continue
		}
		value, why := scalar(m[2], strings.Join(more, " "))
		if why != "" {
			odd(m[1] + ": " + why)
		}
		if m[1] == "name" {
			f.name, f.nameAt = oneLine(value), [2]int{from, i}
		} else {
			f.desc, f.descAt = oneLine(value), [2]int{from, i}
		}
	}
	if f.name == "" {
		bad("the frontmatter has no name")
	}
	if f.desc == "" {
		bad("the frontmatter has no description")
	}
	return
}

// scalar is the text of one value, and what a strict YAML reader would say
// against it.
func scalar(first, more string) (value, why string) {
	first = strings.TrimSpace(first)
	if blockMark.MatchString(first) {
		return more, ""
	}
	all := strings.Join(strings.Fields(first+" "+more), " ")
	if all == "" {
		return "", ""
	}
	switch all[0] {
	case '"':
		dec := json.NewDecoder(strings.NewReader(all))
		var s string
		if dec.Decode(&s) != nil {
			return strings.Trim(all, `"`), "the quoted text is not closed or holds an unknown escape"
		}
		return s, afterQuote(all[dec.InputOffset():])
	case '\'':
		for i := 1; i < len(all); i++ {
			if all[i] != '\'' {
				continue
			}
			if i+1 < len(all) && all[i+1] == '\'' {
				i++
				continue
			}
			return strings.ReplaceAll(all[1:i], "''", "'"), afterQuote(all[i+1:])
		}
		return all[1:], "the quote is never closed"
	case '[', '{', '&', '*', '!', '|', '>', '%', '@', '`', ']', '}', ',', '#':
		return all, "text that begins with " + all[:1] + " needs quotes"
	}
	if i := strings.Index(all, " #"); i >= 0 {
		return all, "text with \" #\" needs quotes"
	}
	if strings.Contains(all, ": ") || strings.HasSuffix(all, ":") || strings.HasPrefix(all, "- ") {
		return all, "text with a colon and a space needs quotes"
	}
	return all, ""
}

func afterQuote(rest string) string {
	if rest == "" || strings.HasPrefix(rest, " #") {
		return ""
	}
	return "text follows the closing quote"
}

// checkSkill says whether a text can be saved as a skill.
func checkSkill(text string) (front, error) {
	f := parseFront(text)
	switch {
	case len(text) > maxSkill:
		return f, fail("invalid", "SKILL.md is longer than %d bytes", maxSkill)
	case !utf8.ValidString(text) || strings.ContainsRune(text, 0):
		return f, fail("invalid", "SKILL.md is not UTF-8 text")
	case f.why != "":
		return f, fail("invalid", "not a usable SKILL.md: %s", f.why)
	case len(f.name) > maxName || !skillName.MatchString(f.name) || reserved.MatchString(f.name):
		return f, fail("invalid", "the name %q must be at most %d small letters, digits and single hyphens, and none the system keeps for itself", cut(f.name, 80), maxName)
	}
	return f, nil
}

var (
	fence  = regexp.MustCompile("(?s)\\A```[a-z]*\n(.*?)\n```\\s*\\z")
	none   = regexp.MustCompile(`(?i)\ANONE\W*\z`)
	opened = regexp.MustCompile(`(?m)^---[ \t]*$`)
	latin  = strings.NewReplacer("ą", "a", "ć", "c", "ę", "e", "ł", "l", "ń", "n", "ó", "o", "ś", "s", "ź", "z", "ż", "z")
	notKey = regexp.MustCompile(`[^a-z0-9]+`)
)

// tidy turns an agent's answer into the text of a draft: without a fence or an
// opening sentence, with a name that can be a folder and a description a YAML
// reader accepts. The human reads the result before it is saved. declined says
// that the agent found nothing worth a skill.
func tidy(answer string) (text string, f front, declined bool) {
	text = strings.TrimSpace(printable(answer))
	if none.MatchString(text) {
		return "", f, true
	}
	if m := fence.FindStringSubmatch(text); m != nil {
		text = strings.TrimSpace(m[1])
	} else if at := opened.FindStringIndex(text); at != nil && at[0] > 0 {
		inside := strings.Contains(text[:at[0]], "```")
		text = text[at[0]:]
		if inside {
			text = strings.TrimSpace(strings.TrimSuffix(text, "```"))
		}
	}
	f = parseFront(text)
	lines := strings.Split(text, "\n")
	set := func(at [2]int, line string) {
		if at[1] > 0 {
			lines[at[0]] = line
			for i := at[0] + 1; i < at[1]; i++ {
				lines[i] = "\x00"
			}
		}
	}
	name := strings.Trim(notKey.ReplaceAllString(latin.Replace(strings.ToLower(f.name)), "-"), "-")
	name = strings.Trim(name[:min(len(name), maxName)], "-")
	set(f.nameAt, "name: "+name)
	if f.note != "" && f.desc != "" {
		var quoted bytes.Buffer
		enc := json.NewEncoder(&quoted)
		enc.SetEscapeHTML(false)
		_ = enc.Encode(f.desc)
		set(f.descAt, "description: "+strings.TrimSpace(quoted.String()))
	}
	text = strings.ReplaceAll(strings.Join(lines, "\n"), "\n\x00", "") + "\n"
	return text, parseFront(text), false
}

// printable drops control and bidirectional characters, so no text can move a
// terminal's cursor or reorder a line. Tabs and line breaks stay.
func printable(s string) string {
	return strings.Map(func(r rune) rune {
		if r == '\n' || r == '\t' {
			return r
		}
		if unicode.IsControl(r) || r == utf8.RuneError || r == 0x200E || r == 0x200F || (r >= 0x202A && r <= 0x202E) || (r >= 0x2066 && r <= 0x2069) {
			return -1
		}
		return r
	}, strings.ToValidUTF8(s, ""))
}

func oneLine(s string) string { return strings.Join(strings.Fields(printable(s)), " ") }

// cut shortens to a number of characters.
func cut(s string, max int) string {
	if r := []rune(s); len(r) > max {
		return string(r[:max-1]) + "…"
	}
	return s
}

func line(s string, max int) string { return cut(oneLine(s), max) }
