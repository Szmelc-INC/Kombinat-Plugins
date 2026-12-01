package term

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"

	tea "github.com/charmbracelet/bubbletea"

	"kombinat/interfaces-tui/src/base"
)

var taskStates = []string{"idea", "planned", "queued", "running", "done", "failed", "dropped"}

func (m *Model) key(k tea.KeyMsg) tea.Cmd {
	key := k.String()
	if key == "ctrl+c" {
		return tea.Quit
	}
	if m.mode == modePalette || m.mode == modePrompt {
		return m.keyInput(k, key)
	}
	m.toast = ""
	switch key {
	case ":", "ctrl+k":
		m.openPalette("")
		return nil
	case "?":
		return m.manual()
	case "ctrl+r":
		return tea.Batch(m.loadEvents(false), m.load("modules", "tasks", "approvals", "config"))
	}
	if m.mode == modeDoc {
		return m.keyDoc(k, key)
	}
	switch key {
	case "q":
		return tea.Quit
	case "tab", "right", "l":
		m.step(1)
	case "shift+tab", "left", "h":
		m.step(-1)
	case "1", "2", "3", "4", "5", "6":
		m.goTo(base.Places[key[0]-'1'])
	case "esc":
		m.filter = ""
	case "/":
		m.ask(m.t.T("prompt.filter"), m.filter, func(s string) tea.Cmd { m.filter = s; m.cursor[m.place] = 0; return nil })
	default:
		if m.place == "config" {
			var cmd tea.Cmd
			m.confView, cmd = m.confView.Update(k)
			return cmd
		}
		return m.keyList(key)
	}
	return nil
}

func (m *Model) step(by int) {
	for i, p := range base.Places {
		if p == m.place {
			m.goTo(base.Places[(i+by+len(base.Places))%len(base.Places)])
			return
		}
	}
}

func (m *Model) goTo(place string) { m.place, m.mode, m.filter = place, modeList, "" }

func (m *Model) keyList(key string) tea.Cmd {
	page := max(1, m.bodyHeight()-1)
	switch key {
	case "j", "down":
		m.move(1)
		return nil
	case "k", "up":
		m.move(-1)
		return nil
	case "pgdown", "ctrl+d":
		m.move(page)
		return nil
	case "pgup", "ctrl+u":
		m.move(-page)
		return nil
	case "g", "home":
		m.cursor[m.place] = 0
		return nil
	case "G", "end":
		m.move(m.rows())
		return nil
	}
	if m.place == "work" && key == "a" {
		m.ask(m.t.T("prompt.task"), "", func(s string) tea.Cmd { return m.addTask(s) })
		return nil
	}
	if m.place == "log" && key == "f" {
		m.failures = !m.failures
		m.cursor["log"] = 0
		return nil
	}
	if m.rows() == 0 {
		return nil
	}
	switch m.place {
	case "inbox":
		if key == "enter" {
			return m.openApproval(m.approvals[m.at()].ID)
		}
	case "work":
		t := m.shownTasks()[m.at()]
		switch key {
		case "enter":
			return m.openTask(t.ID)
		case "<", ">":
			return m.shiftTask(t.ID, t.Status, key)
		case "c":
			m.askComment(t.ID)
		}
	case "modules":
		mod := m.modules[m.at()]
		switch key {
		case "enter":
			m.showDoc(m.moduleDoc(mod))
		case "e":
			return m.lifecycle(mod.Name, "enable")
		case "x":
			return m.lifecycle(mod.Name, "disable")
		case "s":
			if mod.Status == "running" {
				return m.lifecycle(mod.Name, "stop")
			}
			return m.lifecycle(mod.Name, "start")
		case "d":
			return m.docs(mod.Name)
		case "r":
			m.openPalette("run " + mod.Name + " ")
		}
	case "log":
		if key == "enter" {
			m.showDoc(eventDoc(m.shownEvents()[m.at()]))
		}
	}
	return nil
}

func (m *Model) keyDoc(k tea.KeyMsg, key string) tea.Cmd {
	switch key {
	case "esc", "q", "backspace":
		m.mode = modeList
		return nil
	}
	if m.docKind == docTask {
		switch key {
		case "<", ">":
			return m.shiftTask(m.docID, m.state, key)
		case "c":
			m.askComment(m.docID)
			return nil
		}
	}
	if m.docKind == docApproval {
		id, digest := m.docID, m.digest
		switch {
		case key == "a" && m.state == "pending":
			m.ask(m.t.T("prompt.approve", "id", strconv.FormatInt(id, 10)), "", func(s string) tea.Cmd { return m.stamp("approve", id, digest, s) })
			return nil
		case key == "r" && m.state == "pending":
			m.ask(m.t.T("prompt.reject", "id", strconv.FormatInt(id, 10)), "", func(s string) tea.Cmd { return m.stamp("reject", id, digest, s) })
			return nil
		case key == "w" && (m.state == "pending" || m.state == "approved" || m.state == "expired"):
			m.ask(m.t.T("prompt.withdraw", "id", strconv.FormatInt(id, 10)), "", func(s string) tea.Cmd { return m.stamp("withdraw", id, "", s) })
			return nil
		}
	}
	var cmd tea.Cmd
	m.doc, cmd = m.doc.Update(k)
	return cmd
}

// ---- the input line: palette and prompts

func (m *Model) openPalette(text string) {
	m.startInput(modePalette, ":", text)
}

func (m *Model) ask(label, text string, submit func(string) tea.Cmd) {
	m.startInput(modePrompt, label, text)
	m.submit = submit
}

func (m *Model) startInput(to mode, label, text string) {
	m.back, m.mode, m.prompt, m.pick = m.mode, to, label, 0
	m.input.Prompt = label + " "
	m.input.Width = max(1, m.w-len([]rune(label))-4)
	m.input.SetValue(text)
	m.input.CursorEnd()
	m.input.Focus()
}

func (m *Model) keyInput(k tea.KeyMsg, key string) tea.Cmd {
	switch key {
	case "esc":
		m.mode = m.back
		return nil
	case "enter":
		text := strings.TrimSpace(m.input.Value())
		was := m.mode
		m.mode = m.back
		if was == modePrompt {
			return m.submit(text)
		}
		// Enter takes the marked suggestion, unless the line says it all already.
		if s := m.suggestions(); len(s) > 0 && !m.complete(text, s) {
			pick := s[min(m.pick, len(s)-1)]
			if strings.HasSuffix(pick, " ") {
				m.openPalette(pick)
				return nil
			}
			text = pick
		}
		return m.exec(text)
	}
	if m.mode == modePalette {
		switch key {
		case "up", "ctrl+p":
			m.pick = max(0, m.pick-1)
			return nil
		case "down", "ctrl+n":
			m.pick = min(m.pick+1, max(0, len(m.suggestions())-1))
			return nil
		case "tab":
			if s := m.suggestions(); len(s) > 0 {
				m.input.SetValue(s[min(m.pick, len(s)-1)])
				m.input.CursorEnd()
			}
			m.pick = 0
			return nil
		}
		m.pick = 0
	}
	var cmd tea.Cmd
	m.input, cmd = m.input.Update(k)
	return cmd
}

// commands is everything the palette offers right now; a trailing space means "needs more".
func (m *Model) commands() []string {
	var out []string
	for _, p := range base.Places {
		out = append(out, "go "+p)
	}
	if base.Running(m.modules, "tasks") {
		out = append(out, "task add ")
		for _, t := range m.tasks {
			out = append(out, fmt.Sprintf("task open %d", t.ID))
		}
	}
	for _, a := range m.approvals {
		if a.State == "pending" {
			out = append(out, fmt.Sprintf("approval %d", a.ID))
		}
	}
	for _, mod := range m.modules {
		switch mod.Status {
		case "running":
			out = append(out, "run "+mod.Name+" ", "stop "+mod.Name, "disable "+mod.Name)
		case "stopped":
			out = append(out, "start "+mod.Name, "disable "+mod.Name)
		case "disabled":
			out = append(out, "enable "+mod.Name)
		}
		out = append(out, "docs "+mod.Name)
	}
	return append(out, "filter ", "failures", "lang en", "lang pl", "refresh", "manual", "quit")
}

// suggestions are the commands whose letters hold the typed ones in order; better matches first.
func (m *Model) suggestions() []string {
	typed := strings.ToLower(strings.TrimLeft(m.input.Value(), " "))
	var starts, holds, loose []string
	for _, c := range m.commands() {
		switch {
		case strings.HasPrefix(c, typed):
			starts = append(starts, c)
		case strings.Contains(c, typed):
			holds = append(holds, c)
		case fuzzy(c, typed):
			loose = append(loose, c)
		}
	}
	return append(append(starts, holds...), loose...)
}

func fuzzy(s, typed string) bool {
	for _, r := range typed {
		if r == ' ' {
			continue
		}
		i := strings.IndexRune(s, r)
		if i < 0 {
			return false
		}
		s = s[i+len(string(r)):]
	}
	return true
}

var arity = map[string]int{"go": 2, "run": 2, "stop": 2, "start": 2, "enable": 2, "disable": 2, "docs": 2, "approval": 2, "task": 3, "filter": 1, "lang": 2,
	"failures": 1, "refresh": 1, "manual": 1, "quit": 1}

// runnable reports whether the line is a full command already.
func runnable(line string) bool {
	w := base.Split(line)
	return len(w) > 0 && arity[w[0]] > 0 && len(w) >= arity[w[0]]
}

// complete reports whether Enter runs the line as typed: an exact suggestion, or a full command with free text.
func (m *Model) complete(line string, suggestions []string) bool {
	if m.pick > 0 {
		return false
	}
	for _, s := range suggestions {
		if s == line {
			return true
		}
	}
	w := base.Split(line)
	return runnable(line) && (w[0] == "run" || w[0] == "task" && w[1] != "open" || w[0] == "filter")
}

// exec runs one palette line.
func (m *Model) exec(line string) tea.Cmd {
	w := base.Split(line)
	if len(w) == 0 {
		return nil
	}
	if !runnable(line) {
		m.say(m.t.T("error.command", "command", w[0]), true)
		return nil
	}
	bad := func() tea.Cmd {
		m.say(m.t.T("error.argument", "command", w[0]), true)
		return nil
	}
	id := func(s string) int64 {
		n, _ := strconv.ParseInt(strings.TrimPrefix(s, "#"), 10, 64)
		return n
	}
	switch w[0] {
	case "go":
		if !base.IsPlace(w[1]) {
			return bad()
		}
		m.goTo(w[1])
	case "enable", "disable", "start", "stop":
		return m.lifecycle(w[1], w[0])
	case "run":
		return m.run(w[1], w[2:])
	case "docs":
		return m.docs(w[1])
	case "approval":
		return m.openApproval(id(w[1]))
	case "task":
		switch {
		case w[1] == "add":
			return m.addTask(strings.Join(w[2:], " "))
		case w[1] == "open":
			return m.openTask(id(w[2]))
		case w[1] == "status" && len(w) == 4:
			return m.setStatus(id(w[2]), w[3])
		case w[1] == "comment" && len(w) > 3:
			return m.comment(id(w[2]), strings.Join(w[3:], " "))
		}
		return bad()
	case "filter":
		m.filter = strings.Join(w[1:], " ")
		m.mode = modeList
		m.cursor[m.place] = 0
	case "failures":
		m.goTo("log")
		m.failures = true
	case "lang":
		if w[1] != "en" && w[1] != "pl" {
			return bad()
		}
		m.locale, m.t = w[1], base.LoadTexts(w[1])
	case "refresh":
		return tea.Batch(m.loadEvents(false), m.load("modules", "tasks", "approvals", "config"))
	case "manual":
		return m.manual()
	case "quit":
		return tea.Quit
	}
	return nil
}

// ---- actions: each is one API call in the background

func (m *Model) lifecycle(name, action string) tea.Cmd {
	text := m.t.T("did."+action, "name", name)
	return func() tea.Msg {
		return doneMsg{text: text, err: m.c.Lifecycle(name, action), reload: []string{"modules"}}
	}
}

func (m *Model) run(name string, args []string) tea.Cmd {
	m.say(m.t.T("running", "name", name), false)
	return func() tea.Msg {
		r, err := m.c.RunModule(name, "cli", "", args)
		if err != nil {
			return doneMsg{err: err}
		}
		body := r.Stdout
		if s := strings.TrimSpace(r.Stderr + "\n" + r.Error); s != "" {
			body += "\n" + s
		}
		return docMsg{title: fmt.Sprintf("%s · %s · exit %d · %d ms", name, r.Status, r.ExitCode, r.Duration), body: body}
	}
}

func (m *Model) docs(name string) tea.Cmd {
	return func() tea.Msg {
		body, err := m.c.Docs(name)
		return docMsg{title: name, body: body, markdown: true, err: err}
	}
}

func (m *Model) manual() tea.Cmd {
	var b strings.Builder
	b.WriteString(m.t.T("manual.text") + "\n\n| " + m.t.T("manual.key") + " | " + m.t.T("manual.does") + " |\n|---|---|\n")
	for _, k := range base.Keys(m.t) {
		fmt.Fprintf(&b, "| `%s` | %s |\n", k[0], k[1])
	}
	b.WriteString("\n" + m.t.T("manual.commands") + "\n\n```\n" +
		"go PLACE\ntask add TITLE\ntask open ID\ntask status ID STATE\ntask comment ID TEXT\napproval ID\n" +
		"enable|disable|start|stop NAME\nrun NAME ARGS...\ndocs NAME\nfilter TEXT\nfailures\nlang en|pl\nrefresh\nmanual\nquit\n```\n")
	m.showDoc(docMsg{title: m.t.T("manual.title"), body: b.String(), markdown: true})
	return nil
}

func (m *Model) addTask(title string) tea.Cmd {
	if title == "" {
		return nil
	}
	text := m.t.T("did.task", "title", title)
	return func() tea.Msg {
		return doneMsg{text: text, err: m.c.API("tasks", map[string]any{"op": "add", "title": title}, nil), reload: []string{"tasks"}}
	}
}

func (m *Model) shiftTask(id int64, state, key string) tea.Cmd {
	for i, s := range taskStates {
		if s == state {
			if key == ">" {
				i++
			} else {
				i--
			}
			if i < 0 || i >= len(taskStates) {
				return nil
			}
			return m.setStatus(id, taskStates[i])
		}
	}
	return nil
}

func (m *Model) setStatus(id int64, state string) tea.Cmd {
	text := fmt.Sprintf("#%d → %s", id, m.t.T("task."+state))
	then := m.again(docTask, id)
	return func() tea.Msg {
		return doneMsg{text: text, err: m.c.API("tasks", map[string]any{"op": "update", "id": id, "status": state}, nil), reload: []string{"tasks"}, then: then}
	}
}

func (m *Model) askComment(id int64) {
	m.ask(m.t.T("prompt.comment", "id", strconv.FormatInt(id, 10)), "", func(s string) tea.Cmd { return m.comment(id, s) })
}

func (m *Model) comment(id int64, text string) tea.Cmd {
	if text == "" {
		return nil
	}
	then := m.again(docTask, id)
	said := m.t.T("did.comment", "id", strconv.FormatInt(id, 10))
	return func() tea.Msg {
		return doneMsg{text: said, err: m.c.API("tasks", map[string]any{"op": "comment.add", "task": id, "text": text}, nil), reload: []string{"tasks"}, then: then}
	}
}

// stamp sends the digest of the text on the screen, so nothing else can be stamped.
func (m *Model) stamp(op string, id int64, digest, reason string) tea.Cmd {
	req := map[string]any{"op": op, "id": id}
	if digest != "" {
		req["digest"] = digest
	}
	if reason != "" {
		req["reason"] = reason
	}
	text := m.t.T("did."+op, "name", "#"+strconv.FormatInt(id, 10))
	then := m.again(docApproval, id)
	return func() tea.Msg {
		return doneMsg{text: text, err: m.c.API("approvals", req, nil), reload: []string{"approvals"}, then: then}
	}
}

// again reloads the open document after an action on it.
func (m *Model) again(kind docKind, id int64) tea.Cmd {
	if m.mode != modeDoc || m.docKind != kind || m.docID != id {
		return nil
	}
	if kind == docTask {
		return m.openTask(id)
	}
	return m.openApproval(id)
}

func (m *Model) openTask(id int64) tea.Cmd {
	t := m.t
	return func() tea.Msg {
		var d base.TaskDoc
		if err := m.c.API("tasks", map[string]any{"op": "show", "id": id}, &d); err != nil {
			return docMsg{err: err}
		}
		var b strings.Builder
		fmt.Fprintf(&b, "%s: %s · %s: %d · %s\n", t.T("field.state"), t.T("task."+d.Task.Status), t.T("field.priority"), d.Task.Priority, d.Task.Owner)
		if s := string(d.Task.Body); s != "" && s != "{}" && s != "null" {
			b.WriteString("\n" + s + "\n")
		}
		for _, c := range d.Children {
			fmt.Fprintf(&b, "\n  #%d %s (%s)", c.ID, c.Title, t.T("task."+c.Status))
		}
		fmt.Fprintf(&b, "\n%s\n", t.T("field.comments"))
		writeThread(&b, d.Comments, 1)
		return docMsg{kind: docTask, id: id, state: d.Task.Status, title: fmt.Sprintf("#%d %s", id, d.Task.Title), body: b.String()}
	}
}

func writeThread(b *strings.Builder, list []base.Comment, depth int) {
	pad := strings.Repeat("  ", depth)
	for _, c := range list {
		fmt.Fprintf(b, "%s%s · %s\n%s  %s\n", pad, c.Author, c.Created, pad, strings.ReplaceAll(c.Text, "\n", "\n"+pad+"  "))
		writeThread(b, c.Replies, depth+1)
	}
}

func (m *Model) openApproval(id int64) tea.Cmd {
	t := m.t
	return func() tea.Msg {
		var d base.ApprovalDoc
		if err := m.c.API("approvals", map[string]any{"op": "show", "id": id}, &d); err != nil {
			return docMsg{err: err}
		}
		r := d.Request
		var b strings.Builder
		fmt.Fprintf(&b, "%s: %s · %s: %s · %s: %s", t.T("field.state"), t.T("approval."+r.State), t.T("field.tier"), r.Tier, t.T("field.requester"), r.Requester)
		if r.Subject != "" {
			b.WriteString(" · " + r.Subject)
		}
		fmt.Fprintf(&b, "\n%s\n\n%s\n\n%s\n", r.Created, r.Detail, t.T("field.stamps"))
		for _, s := range d.Stamps {
			fmt.Fprintf(&b, "  %s · %s · %s  %s\n", s.Created, s.Verdict, s.By, s.Reason)
		}
		return docMsg{kind: docApproval, id: id, digest: r.Digest, state: r.State, title: fmt.Sprintf("#%d %s", id, r.Title), body: b.String()}
	}
}

func (m *Model) moduleDoc(mod base.Module) docMsg {
	var b strings.Builder
	fmt.Fprintf(&b, "%s\n\n%s: %s\n%s: %s\n", mod.Manifest.Description, m.t.T("field.state"), m.t.T("module."+mod.Status), m.t.T("field.version"), mod.Manifest.Version)
	if len(mod.Manifest.Depends) > 0 {
		fmt.Fprintf(&b, "depends: %s\n", strings.Join(mod.Manifest.Depends, ", "))
	}
	for _, kind := range []string{"api", "cli", "ui", "worker"} {
		if e, ok := mod.Entrypoints[kind]; ok {
			fmt.Fprintf(&b, "%s: %s (%s)\n", kind, e.Path, e.Lang)
		}
	}
	for _, list := range []struct {
		name  string
		items []string
	}{{"api", mod.Manifest.Provides.API}, {"events", mod.Manifest.Provides.Events}, {"problems", mod.Problems}} {
		if len(list.items) > 0 {
			fmt.Fprintf(&b, "\n%s\n  %s\n", list.name, strings.Join(list.items, "\n  "))
		}
	}
	return docMsg{title: mod.Manifest.DisplayName + " (" + mod.Name + ")", body: b.String()}
}

func eventDoc(e base.Event) docMsg {
	payload, _ := json.MarshalIndent(e.Payload, "", "  ")
	return docMsg{title: fmt.Sprintf("#%d %s", e.ID, e.Action), body: fmt.Sprintf("%s\n%s · %s\n\n%s\n\n%s\n",
		e.TS.Local().Format("2006-01-02 15:04:05"), e.Actor, e.Subject, e.Summary, payload)}
}

// ---- mouse

func (m *Model) mouse(e tea.MouseMsg) tea.Cmd {
	by := 0
	switch e.Button {
	case tea.MouseButtonWheelUp:
		by = -3
	case tea.MouseButtonWheelDown:
		by = 3
	case tea.MouseButtonLeft:
		if e.Action != tea.MouseActionPress || m.mode == modePalette || m.mode == modePrompt {
			return nil
		}
		if e.Y == 0 {
			for _, tab := range m.tabs() {
				if e.X >= tab.from && e.X < tab.to {
					m.goTo(tab.place)
				}
			}
		} else if m.mode == modeList && e.Y >= 2 && e.Y-2 < m.bodyHeight() && m.rows() > 0 {
			if row := m.top() + e.Y - 2; row < m.rows() {
				if row == m.at() {
					return m.keyList("enter")
				}
				m.cursor[m.place] = row
			}
		}
		return nil
	}
	if by != 0 {
		switch {
		case m.mode == modeDoc:
			m.doc.SetYOffset(m.doc.YOffset + by)
		case m.mode == modeList && m.place == "config":
			m.confView.SetYOffset(m.confView.YOffset + by)
		case m.mode == modeList:
			m.move(by)
		}
	}
	return nil
}
