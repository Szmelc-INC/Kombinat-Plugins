package ses

import (
	"bufio"
	"bytes"
	"cmp"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

const (
	headBytes    = 64 << 10
	tailBytes    = 512 << 10
	titleRunes   = 90
	promptRunes  = 220
	recheckAfter = 15 * time.Second
)

// Session is one conversation, running or past.
type Session struct {
	ID         string `json:"id"`
	Kind       string `json:"kind"` // interactive, background or history
	Status     string `json:"status"`
	Title      string `json:"title"`
	Project    string `json:"project"`
	Dir        string `json:"dir"`
	Host       string `json:"host"` // linux or windows
	Live       bool   `json:"live"`
	ShortID    string `json:"short_id,omitempty"`
	PID        int    `json:"pid,omitempty"`
	Reason     string `json:"reason,omitempty"`
	LastPrompt string `json:"last_prompt,omitempty"`
	Since      string `json:"since,omitempty"`
	StartedAt  string `json:"started_at,omitempty"`
	Version    string `json:"version,omitempty"`
	Entrypoint string `json:"entrypoint,omitempty"`
	Resume     string `json:"resume,omitempty"` // a command for the human to copy
	// LocalDir is Dir as programs on this machine reach it: under WSL a
	// Windows path is under /mnt. Empty when it is not there.
	LocalDir string `json:"local_dir,omitempty"`

	saved  bool   // a conversation is on the disk, so it can be taken up again
	cut    bool   // a background session whose process went away in the middle of its work
	source string // the configuration directory it comes from
}

// Most urgent first.
var statuses = []string{"waiting", "failed", "working", "ready", "done", "history"}

var jobStatus = map[string]string{
	"blocked": "waiting", "failed": "failed", "done": "done", "stopped": "done", "idle": "ready",
	"working": "working", "running": "working", "starting": "working", "active": "working", "queued": "working",
}

// text reads a JSON string and nothing else: the files belong to another
// program and may change shape at any time.
type text string

func (t *text) UnmarshalJSON(b []byte) error {
	var s string
	if json.Unmarshal(b, &s) == nil {
		*t = text(s)
	}
	return nil
}

// stamp reads epoch milliseconds or an ISO date.
type stamp string

func (t *stamp) UnmarshalJSON(b []byte) error {
	var ms float64
	var s string
	if json.Unmarshal(b, &ms) == nil && ms > 0 {
		*t = stamp(time.UnixMilli(int64(ms)).UTC().Format(time.RFC3339))
	} else if json.Unmarshal(b, &s) == nil {
		if at, err := time.Parse(time.RFC3339, s); err == nil {
			*t = stamp(at.UTC().Format(time.RFC3339))
		}
	}
	return nil
}

type liveFile struct {
	PID             int             `json:"pid"`
	SessionID       text            `json:"sessionId"`
	Dir             text            `json:"cwd"`
	Name            text            `json:"name"`
	NameSource      text            `json:"nameSource"`
	Status          text            `json:"status"`
	WaitingFor      text            `json:"waitingFor"`
	Detail          text            `json:"detail"`
	Version         text            `json:"version"`
	Entrypoint      text            `json:"entrypoint"`
	StartedAt       stamp           `json:"startedAt"`
	StatusUpdatedAt stamp           `json:"statusUpdatedAt"`
	UpdatedAt       stamp           `json:"updatedAt"`
	Spare           json.RawMessage `json:"spare"`
}

type jobFile struct {
	State      text            `json:"state"`
	Detail     text            `json:"detail"`
	Needs      text            `json:"needs"`
	Intent     text            `json:"intent"`
	Name       text            `json:"name"`
	NameSource text            `json:"nameSource"`
	SessionID  text            `json:"sessionId"`
	ResumeID   text            `json:"resumeSessionId"`
	Dir        text            `json:"cwd"`
	Version    text            `json:"cliVersion"`
	CreatedAt  stamp           `json:"createdAt"`
	UpdatedAt  stamp           `json:"updatedAt"`
	Output     json.RawMessage `json:"output"`
}

func (j jobFile) result() string {
	var out struct {
		Result text `json:"result"`
	}
	_ = json.Unmarshal(j.Output, &out)
	return string(out.Result)
}

// about is what a transcript says about itself.
type about struct {
	Size        int64     `json:"size"`
	ModTime     time.Time `json:"mod_time"`
	Checked     time.Time `json:"checked"`
	Dir         string    `json:"dir"`
	Title       string    `json:"title"`
	FirstPrompt string    `json:"first_prompt"`
	LastPrompt  string    `json:"last_prompt"`
}

// reading is one look at every source, with the transcripts already known.
type reading struct {
	cfg   Config
	src   []source
	seen  map[string]about
	dirty bool
	live  alive
}

func newReading(c Config) *reading {
	r := &reading{cfg: c, src: sources(c), seen: map[string]about{}}
	readJSON(dataFile("transcripts.json"), &r.seen)
	return r
}

func (r *reading) save() {
	if r.dirty {
		_ = writeJSON(dataFile("transcripts.json"), r.seen)
	}
}

var idRe = regexp.MustCompile(`^[0-9A-Za-z][0-9A-Za-z-]{7,63}$`)
var notAlnum = regexp.MustCompile(`[^a-zA-Z0-9]`)

// transcript finds the conversation of a session. The agent names a project's
// directory after its path, every other character replaced by a hyphen.
func (s source) transcript(id, dir string) string {
	if !idRe.MatchString(id) {
		return ""
	}
	if dir != "" {
		p := filepath.Join(s.path, "projects", notAlnum.ReplaceAllString(dir, "-"), id+".jsonl")
		if _, err := os.Stat(p); err == nil {
			return p
		}
	}
	found, _ := filepath.Glob(filepath.Join(s.path, "projects", "*", id+".jsonl"))
	if len(found) > 0 {
		return found[0]
	}
	return ""
}

func (r *reading) about(path string) about {
	if path == "" {
		return about{}
	}
	old, known := r.seen[path]
	if known && time.Since(old.Checked) < recheckAfter {
		return old
	}
	st, err := os.Stat(path)
	if err != nil {
		return old
	}
	if known && old.Size == st.Size() && old.ModTime.Equal(st.ModTime()) {
		return old
	}
	now := readAbout(path, st.Size(), old)
	now.Size, now.ModTime, now.Checked = st.Size(), st.ModTime(), time.Now()
	r.seen[path] = now
	r.dirty = true
	return now
}

type titleRow struct {
	Type       string          `json:"type"`
	Dir        text            `json:"cwd"`
	Meta       bool            `json:"isMeta"`
	AITitle    text            `json:"aiTitle"`
	Custom     text            `json:"customTitle"`
	Agent      text            `json:"agentName"`
	Summary    text            `json:"summary"`
	LastPrompt text            `json:"lastPrompt"`
	Message    json.RawMessage `json:"message"`
}

// readAbout looks only at both ends of a transcript: files reach hundreds of
// megabytes, and the agent repeats the title and the last prompt as it goes.
func readAbout(path string, size int64, old about) about {
	f, err := os.Open(path)
	if err != nil {
		return old
	}
	defer f.Close()
	out := old
	titles := map[string]string{}
	first := ""
	scan := func(raw []byte, start bool) {
		for _, l := range bytes.Split(raw, []byte("\n")) {
			if bytes.HasPrefix(l, []byte(`{"type":"api-request`)) || !(start || bytes.Contains(l, []byte("itle")) ||
				bytes.Contains(l, []byte(`"last-prompt"`)) || bytes.Contains(l, []byte(`"agent-name"`)) || bytes.Contains(l, []byte(`"summary"`))) {
				continue
			}
			var row titleRow
			if json.Unmarshal(l, &row) != nil {
				continue
			}
			if start && row.Dir != "" && out.Dir == "" {
				out.Dir = string(row.Dir)
			}
			if start && row.Type == "user" && !row.Meta && first == "" {
				if t := humanText(messageText(row.Message)); t != "" {
					first = t
				}
			}
			for kind, v := range map[string]text{"ai-title": row.AITitle, "custom-title": row.Custom, "agent-name": row.Agent, "summary": row.Summary, "last-prompt": row.LastPrompt} {
				if row.Type == kind && v != "" {
					titles[kind] = string(v)
				}
			}
		}
	}
	head, _ := io.ReadAll(io.LimitReader(f, headBytes))
	scan(head, true)
	if size > headBytes {
		from := max(int64(len(head)), size-tailBytes)
		if _, err := f.Seek(from, io.SeekStart); err == nil {
			tail, _ := io.ReadAll(io.LimitReader(f, tailBytes*2))
			scan(tail, false)
		}
	}
	if t := cmp.Or(titles["custom-title"], titles["agent-name"], titles["ai-title"], titles["summary"]); t != "" {
		out.Title = line(t, titleRunes)
	}
	if first != "" {
		out.FirstPrompt = line(first, promptRunes)
	}
	if t := titles["last-prompt"]; t != "" {
		out.LastPrompt = line(t, promptRunes)
	}
	return out
}

func messageText(raw json.RawMessage) string {
	var m struct {
		Content json.RawMessage `json:"content"`
	}
	if json.Unmarshal(raw, &m) != nil {
		return ""
	}
	for _, b := range blocks(m.Content) {
		if b.Type == "text" && b.Text != "" {
			return b.Text
		}
	}
	return ""
}

func project(dir string) string {
	parts := strings.FieldsFunc(dir, func(r rune) bool { return r == '/' || r == '\\' })
	if len(parts) == 0 {
		return "?"
	}
	return line(parts[len(parts)-1], 60)
}

// title prefers a name a person gave; one the program made up from the host
// loses to the title of the conversation.
func title(name, from text, a about, fallback string) string {
	given := from != "derived" && name != ""
	if given {
		return line(string(name), titleRunes)
	}
	return cmp.Or(a.Title, line(string(name), titleRunes), a.FirstPrompt, fallback)
}

// resume is a command to copy. Paths are quoted for the shell of their system;
// a path that could end the quotes gives no command.
func resume(host, dir, id, short string) string {
	run := "claude --resume " + id
	if short != "" {
		run = "claude attach " + short
	}
	if !idRe.MatchString(id) || (short != "" && notAlnum.MatchString(short)) || strings.ContainsFunc(dir, func(r rune) bool { return r < ' ' || r == '\'' || r == '’' || r == '‘' || r == '‚' || r == '‛' }) {
		return ""
	}
	if dir == "" || short != "" {
		return run
	}
	if host == "windows" {
		return "Set-Location -LiteralPath '" + dir + "'; " + run
	}
	return "cd -- '" + dir + "' && " + run
}

func (s source) host() string {
	if s.windows {
		return "windows"
	}
	return "linux"
}

// List answers every running and background session, most urgent first.
func (r *reading) List() []Session {
	out := []Session{}
	for _, s := range r.src {
		out = append(out, r.listOne(s)...)
	}
	slices.SortStableFunc(out, func(a, b Session) int {
		return cmp.Or(cmp.Compare(slices.Index(statuses, a.Status), slices.Index(statuses, b.Status)), cmp.Compare(b.Since, a.Since))
	})
	return out
}

func (r *reading) listOne(s source) []Session {
	byID := map[string]liveFile{}
	var lives []liveFile
	files, _ := filepath.Glob(filepath.Join(s.path, "sessions", "*.json"))
	for _, f := range files {
		var l liveFile
		// A spare is a warmed-up process without a conversation.
		if !readJSON(f, &l) || (len(l.Spare) > 0 && string(l.Spare) != "false" && string(l.Spare) != "null") || !r.live.check(l.PID, s.windows) {
			continue
		}
		lives = append(lives, l)
		if l.SessionID != "" {
			byID[string(l.SessionID)] = l
		}
	}
	var out []Session
	attached := map[int]bool{}
	jobs, _ := filepath.Glob(filepath.Join(s.path, "jobs", "*", "state.json"))
	for _, f := range jobs {
		var j jobFile
		if !readJSON(f, &j) {
			continue
		}
		id := cmp.Or(string(j.SessionID), string(j.ResumeID))
		if !idRe.MatchString(id) {
			continue
		}
		l, running := byID[id]
		st := cmp.Or(jobStatus[string(j.State)], "working")
		cut := false
		if running {
			attached[l.PID] = true
			if st != "waiting" && st != "failed" {
				if l.WaitingFor != "" {
					st = "waiting"
				} else if l.Status == "busy" {
					st = "working"
				}
			}
		} else if st == "working" {
			cut = true
			st = "done" // its process is gone, whatever the file still says
		}
		why := string(j.Detail)
		switch st {
		case "waiting":
			why = cmp.Or(string(j.Needs), why)
		case "done":
			why = cmp.Or(j.result(), why)
		}
		short := filepath.Base(filepath.Dir(f))
		file := s.transcript(id, string(j.Dir))
		a := r.about(file)
		dir := cmp.Or(string(j.Dir), a.Dir)
		out = append(out, Session{
			ID: id, Kind: "background", Status: st, Title: title(j.Name, j.NameSource, a, short), Project: project(dir), Dir: dir,
			Host: s.host(), Live: running, ShortID: short, PID: l.PID, Reason: line(why, 400),
			LastPrompt: cmp.Or(a.LastPrompt, line(string(j.Intent), promptRunes)), Since: string(cmp.Or(j.UpdatedAt, j.CreatedAt)),
			StartedAt: string(j.CreatedAt), Version: line(string(j.Version), 40), Resume: resume(s.host(), dir, id, short),
			saved: file != "", cut: cut, source: s.path,
		})
	}
	for _, l := range lives {
		if attached[l.PID] {
			continue
		}
		st := "ready"
		if l.WaitingFor != "" {
			st = "waiting"
		} else if l.Status == "busy" {
			st = "working"
		}
		file := s.transcript(string(l.SessionID), string(l.Dir))
		a := r.about(file)
		dir := cmp.Or(string(l.Dir), a.Dir)
		id := string(l.SessionID)
		if !idRe.MatchString(id) {
			id = "pid-" + strconv.Itoa(l.PID)
		}
		out = append(out, Session{
			ID: id, Kind: "interactive", Status: st, Title: title(l.Name, l.NameSource, a, id), Project: project(dir), Dir: dir,
			Host: s.host(), Live: true, PID: l.PID, Reason: line(cmp.Or(string(l.WaitingFor), string(l.Detail)), 400), LastPrompt: a.LastPrompt,
			Since: string(cmp.Or(l.StatusUpdatedAt, l.UpdatedAt)), StartedAt: string(l.StartedAt), Version: line(string(l.Version), 40),
			Entrypoint: line(string(l.Entrypoint), 40), Resume: resume(s.host(), dir, id, ""),
			saved: file != "", source: s.path,
		})
	}
	return out
}

func scratch(dir string) bool {
	d := strings.ToLower(strings.ReplaceAll(dir, `\`, "/")) + "/"
	return strings.HasPrefix(d, "/tmp/") || strings.Contains(d, "/appdata/local/temp/")
}

// History answers past conversations, newest first. Scratch directories are
// test runs, and a file without a title or a prompt is a session nobody used.
func (r *reading) History() []Session {
	type entry struct {
		path string
		at   time.Time
		src  source
	}
	var all []entry
	for _, s := range r.src {
		files, _ := filepath.Glob(filepath.Join(s.path, "projects", "*", "*.jsonl"))
		for _, f := range files {
			if st, err := os.Stat(f); err == nil {
				all = append(all, entry{f, st.ModTime(), s})
			}
		}
	}
	slices.SortFunc(all, func(a, b entry) int { return b.at.Compare(a.at) })
	out := []Session{}
	for _, e := range all[:min(len(all), r.cfg.History.Limit)] {
		a := r.about(e.path)
		id := strings.TrimSuffix(filepath.Base(e.path), ".jsonl")
		name := cmp.Or(a.Title, a.LastPrompt, a.FirstPrompt)
		if name == "" || a.Dir == "" || scratch(a.Dir) || !idRe.MatchString(id) {
			continue
		}
		out = append(out, Session{
			ID: id, Kind: "history", Status: "history", Title: name, Project: project(a.Dir), Dir: a.Dir, Host: e.src.host(),
			LastPrompt: cmp.Or(a.LastPrompt, a.FirstPrompt), Since: e.at.UTC().Format(time.RFC3339), Resume: resume(e.src.host(), a.Dir, id, ""),
		})
	}
	return out
}

func (r *reading) file(id string) (string, error) {
	if !idRe.MatchString(id) {
		return "", fail("invalid", "not a session id")
	}
	for _, s := range r.src {
		if p := s.transcript(id, ""); p != "" {
			return p, nil
		}
	}
	return "", fail("not_found", "no saved conversation for this session")
}

// lineReader reads whole lines of any length and knows where each starts.
type lineReader struct {
	br *bufio.Reader
	at int64
}

func (l *lineReader) next() (raw []byte, at int64, whole bool) {
	raw, err := l.br.ReadBytes('\n')
	at = l.at
	l.at += int64(len(raw))
	return bytes.TrimSuffix(raw, []byte("\n")), at, err == nil
}
