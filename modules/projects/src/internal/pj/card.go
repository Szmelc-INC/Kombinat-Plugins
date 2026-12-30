package pj

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strings"
)

// Card is what a project says about itself.
type Card struct {
	Title     string   `json:"title"`
	About     string   `json:"about"`
	Folders   []string `json:"folders"`
	Exclude   []string `json:"exclude"`
	May       []string `json:"may"`
	Never     []string `json:"never"`
	Knowledge []string `json:"knowledge"`
	Shape     string   `json:"shape"`
}

// Patch is a card as it is sent: what is missing stays as it was.
type Patch struct {
	Title     *string   `json:"title"`
	About     *string   `json:"about"`
	Folders   *[]string `json:"folders"`
	Exclude   *[]string `json:"exclude"`
	May       *[]string `json:"may"`
	Never     *[]string `json:"never"`
	Knowledge *[]string `json:"knowledge"`
	Shape     *string   `json:"shape"`
	Next      *string   `json:"next"`
}

// touchesCard reports whether more than the next step is sent.
func (p Patch) touchesCard() bool {
	p.Next = nil
	return p != Patch{}
}

var shapes = []string{"house", "bug", "cube", "crack", "tower"}

const (
	maxLines = 20
	maxText  = 300
	maxRules = 3000 // bytes of the text for an order
)

func text(key, s string, max int) (string, error) {
	s = line(s, 0)
	if len(s) > max {
		return "", fail("invalid", "%s has at most %d bytes", key, max)
	}
	return s, nil
}

// apply lays a patch over a card and checks the whole.
func (p Patch) apply(c Card) (Card, error) {
	var err error
	for _, f := range []struct {
		key string
		in  *string
		out *string
		max int
	}{{"title", p.Title, &c.Title, 80}, {"about", p.About, &c.About, maxText}, {"shape", p.Shape, &c.Shape, 20}} {
		if f.in != nil {
			if *f.out, err = text(f.key, *f.in, f.max); err != nil {
				return c, err
			}
		}
	}
	for _, f := range []struct {
		key  string
		in   *[]string
		out  *[]string
		path bool
	}{{"folders", p.Folders, &c.Folders, true}, {"exclude", p.Exclude, &c.Exclude, true}, {"knowledge", p.Knowledge, &c.Knowledge, true},
		{"may", p.May, &c.May, false}, {"never", p.Never, &c.Never, false}} {
		if f.in != nil {
			*f.out = nil
			for _, s := range *f.in {
				if strings.TrimSpace(s) == "" {
					continue
				}
				if f.path {
					s, err = localPath(s)
				} else {
					s, err = text("a line of "+f.key, s, maxText)
				}
				if err != nil {
					return c, err
				}
				if s != "" && !slices.Contains(*f.out, s) {
					*f.out = append(*f.out, s)
				}
			}
		}
		if len(*f.out) > maxLines {
			return c, fail("invalid", "%s has at most %d lines", f.key, maxLines)
		}
		if *f.out == nil {
			*f.out = []string{}
		}
	}
	if c.Shape == "" {
		c.Shape = "cube"
	}
	return c, c.check()
}

func (c Card) check() error {
	switch {
	case c.Title == "":
		return fail("invalid", "a project needs a title")
	case len(c.Folders) == 0:
		return fail("invalid", "a project needs at least one folder")
	case !slices.Contains(shapes, c.Shape):
		return fail("invalid", "shape must be %s", strings.Join(shapes, ", "))
	}
	for _, f := range c.Folders {
		if wholeDisk(f) {
			return fail("invalid", "%s is too wide for a project", f)
		}
	}
	for _, x := range c.Exclude {
		if !slices.ContainsFunc(c.Folders, func(f string) bool { return place{key(x)}.within(place{key(f)}) > 0 }) {
			return fail("invalid", "exclude: %s is in none of the project's folders", x)
		}
	}
	// What is forbidden must never be cut from an order, so it has to fit.
	if n := len(strings.Join(c.must("a-name-of-the-usual-length", true), "\n")); n > maxRules-len(cutNote)-1 {
		return fail("invalid", "never and exclude together are too long: an order holds %d bytes, make them shorter", maxRules)
	}
	return nil
}

const cutNote = "(More: kombinat module run projects -- show NAME)"

// must is the part of the rules that is never cut.
func (c Card) must(name string, review bool) []string {
	out := []string{fmt.Sprintf("Project %q (%s). The human confirmed these rules; they hold for this work.", c.Title, name)}
	add := func(head string, lines []string, f func(string) string) {
		if len(lines) > 0 {
			out = append(out, head)
			for _, l := range lines {
				out = append(out, "- "+f(l))
			}
		}
	}
	add("You must not:", c.Never, func(s string) string { return s })
	add("Closed folders, change nothing in them:", c.Exclude, bothPaths)
	if review {
		out = append(out, "When the work is done, hand it in for the human to look at: kombinat module run --stdin review -- submit, with JSON on stdin: "+
			`{"project":"`+name+`","kind":"work","title":"...","how":"how to see it","checked":["..."],"unseen":["what nobody has looked at"],"changed":["..."],"before":"PICTURE","after":"PICTURE"}. `+
			`A question to the human: kind "question" with "options":[{"label":"...","about":"..."}].`)
	}
	return out
}

// rules is the text for an order, at most maxRules bytes.
func (c Card) rules(name string, review bool) string {
	out := strings.Join(c.must(name, review), "\n")
	var more []string
	add := func(head string, lines []string, f func(string) string) {
		for i, l := range lines {
			l = "- " + f(l)
			if i == 0 {
				l = head + "\n" + l
			}
			more = append(more, l)
		}
	}
	add("You may:", c.May, func(s string) string { return s })
	add("Read before you start, as far as the work needs it:", c.Knowledge, bothPaths)
	note := strings.Replace(cutNote, "NAME", name, 1)
	for i, l := range more {
		room := maxRules - len(out) - 1
		if i < len(more)-1 {
			room -= len(note) + 1
		}
		if len(l) > room {
			return out + "\n" + note
		}
		out += "\n" + l
	}
	return out
}

// stamp names one state of a proposal, so that a yes is a yes to what was read.
func (c *Card) stamp() string {
	if c == nil {
		return ""
	}
	raw, _ := json.Marshal(c)
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:6])
}

func same(a, b *Card) bool { return a != nil && b != nil && reflect.DeepEqual(*a, *b) }
