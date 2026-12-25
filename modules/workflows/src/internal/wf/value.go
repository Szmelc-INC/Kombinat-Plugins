package wf

import (
	"encoding/json"
	"regexp"
	"strconv"
	"strings"
)

func (r *Run) holds(c *Cond, prefix string) bool {
	if c == nil {
		return true
	}
	if len(c.All) > 0 {
		for i := range c.All {
			if !r.holds(&c.All[i], prefix) {
				return false
			}
		}
		return true
	}
	if len(c.Any) > 0 {
		for i := range c.Any {
			if r.holds(&c.Any[i], prefix) {
				return true
			}
		}
		return false
	}
	side := func(s string) string { return strings.TrimSpace(r.render(s, prefix, false, 1<<20)) }
	left := side(c.Left)
	if c.Op == "matches" {
		re, err := regexp.Compile(c.Right)
		return err == nil && re.MatchString(left)
	}
	right := side(c.Right)
	low, want := strings.ToLower(left), strings.ToLower(right)
	switch c.Op {
	case "equals":
		return low == want
	case "not_equals":
		return low != want
	case "contains":
		return strings.Contains(low, want)
	case "not_contains":
		return !strings.Contains(low, want)
	case "empty":
		return left == ""
	case "not_empty":
		return left != ""
	case "yes", "no":
		yes, ok := yesNo(left)
		return ok && yes == (c.Op == "yes")
	case "gt", "lt":
		a, err1 := strconv.ParseFloat(left, 64)
		b, err2 := strconv.ParseFloat(right, 64)
		return err1 == nil && err2 == nil && (c.Op == "gt" && a > b || c.Op == "lt" && a < b)
	}
	return false
}

func yesNo(s string) (yes, ok bool) {
	word := strings.ToLower(strings.TrimLeft(s, " \t\r\n*_`\"'#"))
	if i := strings.IndexFunc(word, func(c rune) bool { return !(c >= 'a' && c <= 'z') }); i >= 0 {
		word = word[:i]
	}
	switch word {
	case "yes", "true", "tak", "pass", "passed":
		return true, true
	case "no", "false", "nie", "fail", "failed":
		return false, true
	}
	return false, false
}

// readAnswer turns an agent's answer into the value later steps read.
func readAnswer(kind, answer string, most int) (any, error) {
	switch kind {
	case "yesno":
		yes, ok := yesNo(answer)
		if !ok {
			return nil, fail("invalid", "the answer does not begin with yes or no")
		}
		return yes, nil
	case "json":
		v, ok := firstJSON(answer)
		if !ok {
			return nil, fail("invalid", "the answer holds no JSON object or list")
		}
		if n := len(plain(v)); n > most {
			return nil, fail("invalid", "the answer's JSON is %d bytes; limits.value_max_bytes is %d", n, most)
		}
		return v, nil
	}
	return cut(strings.TrimSpace(answer), most), nil
}

// firstJSON finds the first object or list in a text, inside a code fence or prose.
func firstJSON(s string) (any, bool) {
	for i, tries := 0, 0; i < len(s) && tries < 50; i++ {
		if s[i] != '{' && s[i] != '[' {
			continue
		}
		tries++
		var v any
		if json.NewDecoder(strings.NewReader(s[i:])).Decode(&v) == nil {
			return v, true
		}
	}
	return nil, false
}

// items reads the list of a foreach: a JSON list, or one item per line.
func (r *Run) items(s *Step, prefix string) []any {
	var list []any
	text := strings.TrimSpace(s.Items)
	if m := refRE.FindString(text); m == text && m != "" {
		if l, ok := r.lookup(refRE.FindStringSubmatch(m)[1], prefix).v.([]any); ok {
			list = l
		}
	}
	if list == nil {
		full := r.render(text, prefix, false, 1<<20)
		if v, ok := firstJSON(full); ok && strings.HasPrefix(strings.TrimSpace(full), "[") {
			list, _ = v.([]any)
		} else {
			for _, l := range strings.Split(full, "\n") {
				if l = strings.TrimSpace(strings.TrimLeft(strings.TrimSpace(l), "-*•")); l != "" {
					list = append(list, l)
				}
			}
		}
	}
	return list
}
