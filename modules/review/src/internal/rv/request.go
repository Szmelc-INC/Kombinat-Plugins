package rv

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

// Remark is a mark as an agent reads it: pixels, words and paths.
type Remark struct {
	N       int        `json:"n"`
	Picture string     `json:"picture"`
	Place   string     `json:"place"`
	X       int        `json:"x"`
	Y       int        `json:"y"`
	W       int        `json:"w"`
	H       int        `json:"h"`
	OfW     int        `json:"picture_w"`
	OfH     int        `json:"picture_h"`
	Text    string     `json:"text"`
	Refs    [][]string `json:"refs"`
}

// place names the ninth of the picture the middle of a mark lies in.
func (m Mark) place() string {
	third := func(v float64) int { return min(2, int(v*3)) }
	return [3][3]string{{"tl", "t", "tr"}, {"l", "c", "r"}, {"bl", "b", "br"}}[third(m.Y+m.H/2)][third(m.X+m.W/2)]
}

func (d *desk) remarks(x *Item, t func(string, ...string) string) []Remark {
	out := []Remark{}
	for _, m := range x.Marks {
		p := x.After
		if m.Picture == "before" {
			p = x.Before
		}
		if p == nil {
			continue
		}
		s := m.spot(p.W, p.H)
		r := Remark{N: m.N, Picture: m.Picture, Place: t("agent.place." + m.place()), X: s.Min.X, Y: s.Min.Y, W: s.Dx(), H: s.Dy(), OfW: p.W, OfH: p.H, Text: m.Text, Refs: [][]string{}}
		for _, f := range m.Refs {
			r.Refs = append(r.Refs, bothPaths(filepath.Join(d.store.dir(x.ID), f)))
		}
		out = append(out, r)
	}
	return out
}

// request is the correction the human asks for, as the prompt of an agent. One
// too long for a prompt is kept in a file, and the prompt says where.
func (d *desk) request(x *Item) string {
	t := texts(d.cfg.Output.Locale)
	id := strconv.FormatInt(x.ID, 10)
	head := t("agent.head", "{title}", x.Title, "{id}", id, "{round}", strconv.Itoa(x.Round))
	tail := t("agent.again", "{id}", id)
	paths := func(p []string) string { return "\n   " + strings.Join(p, "\n   ") }
	var b strings.Builder
	if x.Note != "" {
		fmt.Fprintf(&b, "%s\n%s\n\n", t("agent.note"), x.Note)
	}
	marks := d.remarks(x, t)
	if len(marks) > 0 {
		b.WriteString(t("agent.places") + "\n")
	}
	for _, m := range marks {
		where := t("agent.point", "{x}", strconv.Itoa(m.X), "{y}", strconv.Itoa(m.Y))
		if m.W > 0 && m.H > 0 {
			where = t("agent.frame", "{x}", strconv.Itoa(m.X), "{y}", strconv.Itoa(m.Y), "{w}", strconv.Itoa(m.W), "{h}", strconv.Itoa(m.H))
		}
		fmt.Fprintf(&b, "%d. %s, %s, %s (%d × %d px)\n", m.N, t("agent."+m.Picture), m.Place, where, m.OfW, m.OfH)
		if m.Text != "" {
			fmt.Fprintf(&b, "   %s\n", strings.ReplaceAll(m.Text, "\n", "\n   "))
		}
		for _, r := range m.Refs {
			fmt.Fprintf(&b, "   %s%s\n", t("agent.ref"), strings.ReplaceAll(paths(r), "\n", "\n   "))
		}
	}
	for _, name := range []string{"before", "after"} {
		if !slices.ContainsFunc(marks, func(m Remark) bool { return m.Picture == name }) {
			continue
		}
		p := x.After
		if name == "before" {
			p = x.Before
		}
		if f := x.Marked[name]; f != "" {
			fmt.Fprintf(&b, "\n%s%s\n", t("agent.drawn", "{picture}", t("agent."+name)), paths(bothPaths(filepath.Join(d.store.dir(x.ID), f))))
		}
		fmt.Fprintf(&b, "\n%s%s\n", t("agent.clean", "{picture}", t("agent."+name)), paths(bothPaths(filepath.Join(d.store.dir(x.ID), p.File))))
	}
	text := head + "\n\n" + strings.TrimSpace(b.String()) + "\n\n" + tail
	if len(text) <= requestBytes {
		return text
	}
	file := d.store.requestFile(x.ID)
	if err := write(file, []byte(text+"\n")); err != nil {
		return text
	}
	return head + "\n\n" + t("agent.long", "{count}", strconv.Itoa(len(marks))) + paths(bothPaths(file)) + "\n\n" + tail
}

// Answer is what the human decided, for the agents of a project.
type Answer struct {
	ID        int64    `json:"id"`
	Project   string   `json:"project"`
	Kind      string   `json:"kind"`
	State     string   `json:"state"`
	Title     string   `json:"title"`
	Answer    string   `json:"answer,omitempty"`
	Note      string   `json:"note,omitempty"`
	Marks     []Remark `json:"marks,omitempty"`
	Round     int      `json:"round"`
	DecidedAt string   `json:"decided_at"`
	Sent      int64    `json:"sent,omitempty"`
	Text      string   `json:"text,omitempty"`
}

// answers are the answers and open corrections, the newest decision first.
func (d *desk) answers(project string, any bool, limit int) ([]Answer, error) {
	all, err := d.store.all()
	if err != nil {
		return nil, err
	}
	all = slices.DeleteFunc(all, func(x *Item) bool {
		return x.State != stateAnswered && x.State != stateFix || !any && x.Project != project
	})
	slices.SortStableFunc(all, func(a, b *Item) int { return strings.Compare(b.DecidedAt, a.DecidedAt) })
	t := texts(d.cfg.Output.Locale)
	out := []Answer{}
	size := 0
	for _, x := range all[:min(len(all), limit)] {
		a := Answer{ID: x.ID, Project: x.Project, Kind: x.Kind, State: x.State, Title: x.Title, Answer: x.Answer, Note: x.Note, Round: x.Round, DecidedAt: x.DecidedAt, Sent: x.Sent}
		if x.State == stateFix {
			a.Marks, a.Text = d.remarks(x, t), d.request(x)
		}
		raw, _ := json.Marshal(a)
		if size += len(raw); size > answerBytes && len(out) > 0 {
			break
		}
		out = append(out, a)
	}
	return out, nil
}
