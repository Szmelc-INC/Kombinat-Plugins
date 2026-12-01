package term

import (
	"fmt"
	"strings"

	"github.com/charmbracelet/glamour"
	gansi "github.com/charmbracelet/glamour/ansi"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
	"github.com/muesli/termenv"

	"kombinat/interfaces-tui/src/base"
)

type styles struct {
	text, bold, mute, silver, accent, bad, high, line, tab, row lipgloss.Style
}

func newStyles(cfg base.Config) styles {
	c := func(s string) lipgloss.Color { return lipgloss.Color(s) }
	n := lipgloss.NewStyle
	return styles{
		text:   n(),
		bold:   n().Bold(true),
		mute:   n().Foreground(c(cfg.Colors.Mute)),
		silver: n().Foreground(c(cfg.Colors.Silver)),
		accent: n().Foreground(c(cfg.Colors.AccentText)),
		bad:    n().Foreground(c(cfg.Colors.DangerText)),
		high:   n().Foreground(c("#000000")).Background(c(cfg.Colors.Highlight)),
		line:   n().Foreground(c(cfg.Colors.Line)),
		tab:    n().Bold(true).Foreground(c("#ffffff")).Background(c(cfg.Colors.Accent)),
		row:    n().Foreground(c("#ffffff")).Background(c(cfg.Colors.Accent)),
	}
}

// markdown renders with the palette only: the stock styles bring colors of their own.
func (m *Model) markdown(s string) string {
	str := func(v string) *string { return &v }
	yes, two, zero := true, uint(2), uint(0)
	head := gansi.StyleBlock{StylePrimitive: gansi.StylePrimitive{Bold: &yes, Color: str(m.cfg.Colors.AccentText), BlockSuffix: "\n"}}
	st := gansi.StyleConfig{
		Document:   gansi.StyleBlock{Margin: &zero},
		Paragraph:  gansi.StyleBlock{},
		BlockQuote: gansi.StyleBlock{StylePrimitive: gansi.StylePrimitive{Color: str(m.cfg.Colors.Silver)}, Indent: &two, IndentToken: str("| ")},
		List:       gansi.StyleList{LevelIndent: 2},
		Heading:    head, H1: head, H2: head, H3: head, H4: head, H5: head, H6: head,
		Strong:         gansi.StylePrimitive{Bold: &yes},
		Emph:           gansi.StylePrimitive{Italic: &yes},
		Link:           gansi.StylePrimitive{Color: str(m.cfg.Colors.AccentText), Underline: &yes},
		LinkText:       gansi.StylePrimitive{Color: str(m.cfg.Colors.AccentText)},
		Item:           gansi.StylePrimitive{BlockPrefix: "- "},
		Enumeration:    gansi.StylePrimitive{BlockPrefix: ". "},
		Code:           gansi.StyleBlock{StylePrimitive: gansi.StylePrimitive{Color: str(m.cfg.Colors.Silver)}},
		CodeBlock:      gansi.StyleCodeBlock{StyleBlock: gansi.StyleBlock{StylePrimitive: gansi.StylePrimitive{Color: str(m.cfg.Colors.Silver)}, Margin: &two}},
		Table:          gansi.StyleTable{},
		HorizontalRule: gansi.StylePrimitive{Color: str(m.cfg.Colors.Line), Format: "\n--------\n"},
	}
	opts := []glamour.TermRendererOption{glamour.WithStyles(st), glamour.WithWordWrap(max(20, m.doc.Width-1))}
	if lipgloss.ColorProfile() == termenv.Ascii {
		opts = append(opts, glamour.WithColorProfile(termenv.Ascii))
	}
	r, err := glamour.NewTermRenderer(opts...)
	if err != nil {
		return s
	}
	out, err := r.Render(s)
	if err != nil {
		return s
	}
	return strings.Trim(out, "\n")
}

type tab struct {
	place, label string
	from, to     int
}

func (m *Model) tabs() []tab {
	var out []tab
	x := len("KOMBINAT") + 2
	for i, p := range base.Places {
		label := fmt.Sprintf(" %d %s ", i+1, m.t.T("place."+p))
		w := ansi.StringWidth(label)
		out = append(out, tab{p, label, x, x + w})
		x += w
	}
	return out
}

// View draws one frame of exactly m.h lines, none wider than m.w.
func (m *Model) View() string {
	var head strings.Builder
	head.WriteString(m.st.bold.Render("KOMBINAT") + "  ")
	for _, tb := range m.tabs() {
		switch {
		case tb.place == m.place:
			head.WriteString(m.st.tab.Render(tb.label))
		case tb.place == "inbox" && m.pending() > 0:
			head.WriteString(m.st.high.Render(tb.label))
		default:
			head.WriteString(m.st.silver.Render(tb.label))
		}
	}
	rule := m.st.line.Render(strings.Repeat("─", max(0, m.w)))
	body := m.body()
	if m.mode == modePalette {
		body = m.palette(body)
	}
	lines := append([]string{head.String(), rule}, fit(body, m.bodyHeight())...)
	lines = append(lines, rule, m.footer())
	for i, l := range lines {
		lines[i] = ansi.Truncate(l, m.w, "…")
	}
	if len(lines) > m.h {
		lines = lines[:m.h]
	}
	return strings.Join(lines, "\n")
}

func fit(lines []string, n int) []string {
	for len(lines) < n {
		lines = append(lines, "")
	}
	return lines[:n]
}

func (m *Model) footer() string {
	if m.mode == modePalette || m.mode == modePrompt {
		return m.input.View()
	}
	if m.err != nil {
		return m.st.bad.Render("× " + base.Line(m.err.Error()))
	}
	if m.toast != "" {
		if m.toastBad {
			return m.st.bad.Render("× " + m.toast)
		}
		return m.st.accent.Render("■ " + m.toast)
	}
	hint := "hint." + m.place
	if m.mode == modeDoc {
		hint = [...]string{"hint.doc", "hint.doc.task", "hint.doc.approval"}[m.docKind]
	}
	s := m.t.T(hint)
	if m.filter != "" && m.mode == modeList {
		s = m.t.T("filtered", "text", base.Line(m.filter)) + " · " + s
	}
	return m.st.mute.Render(s)
}

func (m *Model) body() []string {
	mode := m.mode
	if mode == modePalette || mode == modePrompt {
		mode = m.back
	}
	if mode == modeDoc {
		return append([]string{m.st.bold.Render(m.docTitle), ""}, strings.Split(m.doc.View(), "\n")...)
	}
	switch m.place {
	case "home":
		return m.home()
	case "inbox":
		if !base.Running(m.modules, "approvals") {
			return []string{m.st.mute.Render(m.t.T("needs", "name", "approvals"))}
		}
		return m.list(len(m.approvals), m.t.T("empty.inbox"), func(i int) (string, lipgloss.Style) {
			a := m.approvals[i]
			st := m.st.silver
			switch a.State {
			case "pending":
				st = m.st.accent
			case "rejected", "expired":
				st = m.st.bad
			}
			return cells(6, fmt.Sprintf("#%d", a.ID), 14, m.t.T("approval."+a.State), 7, a.Tier, 16, a.Requester, 0, a.Title), st
		})
	case "work":
		if !base.Running(m.modules, "tasks") {
			return []string{m.st.mute.Render(m.t.T("needs", "name", "tasks"))}
		}
		tasks := m.shownTasks()
		return m.list(len(tasks), m.t.T("empty.work"), func(i int) (string, lipgloss.Style) {
			t := tasks[i]
			st := m.st.text
			switch t.Status {
			case "running":
				st = m.st.accent
			case "failed":
				st = m.st.bad
			case "done", "dropped":
				st = m.st.mute
			}
			return cells(6, fmt.Sprintf("#%d", t.ID), 14, m.t.T("task."+t.Status), 5, fmt.Sprint(t.Priority), 14, t.Owner, 0, t.Title), st
		})
	case "modules":
		return m.list(len(m.modules), m.t.T("empty.modules"), func(i int) (string, lipgloss.Style) {
			mod := m.modules[i]
			return cells(18, mod.Name, 10, mod.Manifest.Version, 14, m.t.T("module."+mod.Status), 0, mod.Manifest.Description), m.moduleStyle(mod.Status)
		})
	case "log":
		events := m.shownEvents()
		return m.list(len(events), m.t.T("empty.log"), func(i int) (string, lipgloss.Style) { return m.eventRow(events[i]) })
	case "config":
		if m.config == "" {
			return nil
		}
		return strings.Split(m.confView.View(), "\n")
	}
	return nil
}

func (m *Model) moduleStyle(status string) lipgloss.Style {
	switch status {
	case "running":
		return m.st.accent
	case "invalid":
		return m.st.bad
	}
	return m.st.mute
}

func (m *Model) eventRow(e base.Event) (string, lipgloss.Style) {
	st := m.st.silver
	if e.Failed() {
		st = m.st.bad
	}
	return cells(14, e.TS.Local().Format("01-02 15:04:05"), 8, e.Actor, 24, e.Action, 0, e.Summary), st
}

// cells pads pairs of width and text; width 0 is the rest of the line.
func cells(pairs ...any) string {
	var b strings.Builder
	for i := 0; i+1 < len(pairs); i += 2 {
		w, s := pairs[i].(int), base.Line(pairs[i+1].(string))
		if w == 0 {
			b.WriteString(s)
			continue
		}
		s = ansi.Truncate(s, w, "…")
		b.WriteString(s + strings.Repeat(" ", max(0, w-ansi.StringWidth(s))+1))
	}
	return b.String()
}

// top is the first row a list shows: the window follows the cursor.
func (m *Model) top() int {
	return max(0, min(m.at()-m.bodyHeight()/2, m.rows()-m.bodyHeight()))
}

func (m *Model) list(n int, empty string, row func(int) (string, lipgloss.Style)) []string {
	if n == 0 {
		return []string{m.st.mute.Render(empty)}
	}
	var out []string
	for i := m.top(); i < n && len(out) < m.bodyHeight(); i++ {
		s, st := row(i)
		s = ansi.Truncate(" "+s, max(1, m.w), "…")
		if i == m.at() {
			out = append(out, m.st.row.Render(s+strings.Repeat(" ", max(0, m.w-ansi.StringWidth(s)))))
		} else {
			out = append(out, st.Render(s))
		}
	}
	return out
}

func (m *Model) home() []string {
	running := 0
	for _, mod := range m.modules {
		if mod.Status == "running" {
			running++
		}
	}
	var out []string
	title := func(s string) { out = append(out, m.st.bold.Render(s)) }
	if base.Running(m.modules, "approvals") {
		s := " " + m.t.T("home.waiting", "n", fmt.Sprint(m.pending())) + " "
		if m.pending() > 0 {
			out = append(out, m.st.high.Render(s), "")
		} else {
			out = append(out, m.st.mute.Render(s), "")
		}
	}
	title(m.t.T("home.modules", "running", fmt.Sprint(running), "n", fmt.Sprint(len(m.modules))))
	var names []string
	for _, mod := range m.modules {
		names = append(names, m.moduleStyle(mod.Status).Render(base.Line(mod.Name)))
	}
	out = append(out, strings.Split(lipgloss.NewStyle().Width(max(1, m.w-2)).Render(strings.Join(names, "  ")), "\n")...)
	if base.Running(m.modules, "tasks") {
		count := map[string]int{}
		for _, t := range m.tasks {
			count[t.Status]++
		}
		var parts []string
		for _, s := range taskStates {
			if count[s] > 0 {
				parts = append(parts, fmt.Sprintf("%s: %d", m.t.T("task."+s), count[s]))
			}
		}
		out = append(out, "")
		title(m.t.T("home.work", "n", fmt.Sprint(len(m.tasks))))
		out = append(out, m.st.silver.Render(strings.Join(parts, "  ")))
	}
	var failed []string
	for i := len(m.events) - 1; i >= 0 && len(failed) < 5; i-- {
		if m.events[i].Failed() {
			s, st := m.eventRow(m.events[i])
			failed = append(failed, st.Render(s))
		}
	}
	out = append(out, "")
	title(m.t.T("home.failures"))
	if len(failed) == 0 {
		failed = []string{m.st.mute.Render(m.t.T("home.nofailures"))}
	}
	out = append(append(out, failed...), "")
	title(m.t.T("home.recent"))
	for i := len(m.events) - 1; i >= 0 && len(out) < m.bodyHeight(); i-- {
		s, st := m.eventRow(m.events[i])
		out = append(out, st.Render(s))
	}
	return out
}

// palette lays the suggestions over the bottom of the body.
func (m *Model) palette(body []string) []string {
	s := m.suggestions()
	n := min(len(s), max(1, m.bodyHeight()/2))
	from := max(0, min(m.pick-n+1, len(s)-n))
	body = fit(body, m.bodyHeight())
	body = append([]string(nil), body[:m.bodyHeight()-n]...)
	for i := from; i < from+n; i++ {
		row := "  " + base.Line(s[i])
		if i == m.pick {
			body = append(body, m.st.row.Render(row+strings.Repeat(" ", max(0, m.w-ansi.StringWidth(row)))))
		} else {
			body = append(body, m.st.silver.Render(row))
		}
	}
	return body
}
