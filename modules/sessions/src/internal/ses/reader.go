package ses

import (
	"bufio"
	"bytes"
	"encoding/base64"
	"encoding/json"
	"io"
	"os"
	"path"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"
)

const (
	chunkBytes   = 4 << 20
	scanBytes    = 64 << 20
	pageBytes    = 480 << 10 // the core keeps 1 MiB of a run's output
	textRunes    = 40000
	detailRunes  = 4000
	resultRunes  = 3000
	fullRunes    = 200000
	fileBytes    = 300 << 10
	pictureBytes = 700 << 10
)

// Entry is one thing a conversation shows: what the human or the agent said, a
// tool call, its result, a summary of what came before, or an interruption.
type Entry struct {
	Kind     string    `json:"kind"`
	At       string    `json:"at,omitempty"`
	Offset   int64     `json:"offset"`
	Block    int       `json:"block"`
	Text     string    `json:"text,omitempty"`
	Length   int       `json:"length,omitempty"` // the whole length, when text is shorter
	Tool     string    `json:"tool,omitempty"`
	Detail   string    `json:"detail,omitempty"`
	Command  bool      `json:"command,omitempty"`
	Failed   bool      `json:"failed,omitempty"`
	Told     bool      `json:"told,omitempty"` // the human wrote it while the agent worked
	Pictures []Picture `json:"pictures,omitempty"`
}

// Picture is a place in the conversation: a line, a block, and a part of it.
type Picture struct {
	Offset int64 `json:"offset"`
	Block  int   `json:"block"`
	Part   int   `json:"part"` // -1: the block itself
}

// Page is a run of entries. Start and end are positions in the file: start
// pages back, end asks for what was added since.
type Page struct {
	Entries []Entry `json:"entries"`
	Start   int64   `json:"start"`
	End     int64   `json:"end"`
	More    bool    `json:"more"`
}

type block struct {
	Type    string          `json:"type"`
	Text    string          `json:"text"`
	Name    string          `json:"name"`
	Input   json.RawMessage `json:"input"`
	Content json.RawMessage `json:"content"`
	IsError bool            `json:"is_error"`
	Source  struct {
		Type string `json:"type"`
		Data string `json:"data"`
	} `json:"source"`
}

// blocks reads a message's content: a string, or a list of blocks. A block of
// an unknown shape stays as an empty one, so positions keep their numbers.
func blocks(raw json.RawMessage) []block {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return []block{{Type: "text", Text: s}}
	}
	var list []json.RawMessage
	_ = json.Unmarshal(raw, &list)
	out := make([]block, len(list))
	for i, r := range list {
		if json.Unmarshal(r, &out[i]) != nil {
			out[i] = block{}
		}
	}
	return out
}

func (b block) picture() bool { return b.Type == "image" && b.Source.Type == "base64" }

var (
	reminder    = regexp.MustCompile(`(?s)<system-reminder[^>]*>.*?</system-reminder[^>]*>`)
	commandName = regexp.MustCompile(`(?s)<command-name>\s*(.*?)\s*</command-name>`)
	commandArgs = regexp.MustCompile(`(?s)<command-args>\s*(.*?)\s*</command-args>`)
	pasteTags   = regexp.MustCompile(`</?pasted_content\b[^>]*>`)
	// Wrappers the program adds by itself. Anything else stays visible, so
	// nothing a human wrote can vanish.
	added = regexp.MustCompile(`^(?:<(?:task-notification|local-command-|command-|bash-|user-prompt-submit-hook|teammate-message|cross-session-message)|\[Image: )`)
)

// humanText is what a person typed in a message, or "" when the program wrote it.
func humanText(s string) string {
	s = strings.TrimSpace(reminder.ReplaceAllString(s, ""))
	if m := commandName.FindStringSubmatch(s); m != nil && strings.HasPrefix(s, "<") {
		args := ""
		if a := commandArgs.FindStringSubmatch(s); a != nil {
			args = a[1]
		}
		return strings.TrimSpace(m[1] + " " + args)
	}
	if added.MatchString(s) {
		return ""
	}
	return strings.TrimSpace(pasteTags.ReplaceAllString(s, ""))
}

// What the human writes to a job of the worker while it works reaches the agent through a hook of
// the fleet's claude adapter, between two lines with a mark of that run (claude-inbox.sh).
const (
	handoverHead = "--- message from the human, "
	handoverTail = "--- end of the message, "
)

// handedOver is what the human wrote in a hook's answer, or "" when the hook is another one.
func handedOver(raw json.RawMessage) string {
	var parts []string
	if json.Unmarshal(raw, &parts) != nil {
		return ""
	}
	var said []string
	for _, p := range parts {
		head, rest, ok := strings.Cut(strings.TrimSpace(p), "\n")
		if !ok || !strings.HasPrefix(head, handoverHead) {
			continue
		}
		if text, ok := strings.CutSuffix(rest, handoverTail+strings.TrimPrefix(head, handoverHead)); ok {
			said = append(said, strings.TrimSpace(text))
		}
	}
	return strings.Join(said, "\n\n")
}

type row struct {
	Type      string `json:"type"`
	Timestamp text   `json:"timestamp"`
	Side      bool   `json:"isSidechain"`
	Meta      bool   `json:"isMeta"`
	Compact   bool   `json:"isCompactSummary"`
	Message   struct {
		Content json.RawMessage `json:"content"`
	} `json:"message"`
	Attachment struct {
		Type   text            `json:"type"`
		Human  json.RawMessage `json:"humanTurn"`
		Prompt text            `json:"prompt"`
		// Content of a hook's answer: a list of texts.
		Content json.RawMessage `json:"content"`
	} `json:"attachment"`
}

func shorten(e *Entry, s string, max int) {
	t, whole := cut(s, max)
	e.Text = t
	if whole > max {
		e.Length = whole
	}
}

// entries reads one line. Most lines hold none, and looking before decoding
// keeps that cheap: copies of whole requests are the bulk of a big file.
func entries(raw []byte, at int64) []Entry {
	if bytes.HasPrefix(raw, []byte(`{"type":"api-request`)) || !(bytes.Contains(raw, []byte(`"type":"user"`)) ||
		bytes.Contains(raw, []byte(`"type":"assistant"`)) || bytes.Contains(raw, []byte(`"queued_command"`)) || bytes.Contains(raw, []byte(handoverHead))) {
		return nil
	}
	var r row
	if json.Unmarshal(raw, &r) != nil || r.Side {
		return nil
	}
	base := Entry{At: string(r.Timestamp), Offset: at}
	switch r.Type {
	case "attachment": // typed while the agent was working
		if r.Attachment.Type == "hook_additional_context" {
			if t := handedOver(r.Attachment.Content); t != "" {
				base.Kind, base.Told = "user", true
				shorten(&base, t, textRunes)
				return []Entry{base}
			}
			return nil
		}
		if r.Attachment.Type == "queued_command" && len(r.Attachment.Human) > 0 && string(r.Attachment.Human) != "false" && string(r.Attachment.Human) != "null" {
			if t := humanText(string(r.Attachment.Prompt)); t != "" {
				base.Kind = "user"
				shorten(&base, t, textRunes)
				return []Entry{base}
			}
		}
	case "assistant":
		return agentEntries(blocks(r.Message.Content), base)
	case "user":
		return userEntries(r, base)
	}
	return nil
}

func agentEntries(bs []block, base Entry) []Entry {
	var out []Entry
	for i, b := range bs {
		e := base
		e.Block = i
		switch {
		case b.Type == "text" && strings.TrimSpace(b.Text) != "":
			e.Kind = "agent"
			shorten(&e, b.Text, textRunes)
		case b.Type == "tool_use" || b.Type == "server_tool_use":
			e.Kind, e.Tool = "tool", line(b.Name, 80)
			e.Text, e.Detail = toolText(b)
		default:
			continue
		}
		out = append(out, e)
	}
	return out
}

func userEntries(r row, base Entry) []Entry {
	bs := blocks(r.Message.Content)
	if r.Compact {
		base.Kind = "summary"
		var all []string
		for _, b := range bs {
			all = append(all, b.Text)
		}
		shorten(&base, strings.Join(all, "\n"), textRunes)
		return []Entry{base}
	}
	if r.Meta {
		return nil
	}
	var out []Entry
	var said []string
	mine := base
	mine.Kind = "user"
	for i, b := range bs {
		e := base
		e.Block = i
		switch {
		case b.Type == "tool_result":
			t, pics := resultText(b, base.Offset, i)
			e.Kind, e.Failed, e.Pictures = "result", b.IsError, pics
			shorten(&e, t, resultRunes)
			out = append(out, e)
		case b.picture():
			mine.Pictures = append(mine.Pictures, Picture{base.Offset, i, -1})
		case strings.HasPrefix(strings.TrimSpace(b.Text), "[Request interrupted"):
			e.Kind = "interrupted"
			out = append(out, e)
		case b.Type == "text":
			if t := humanText(b.Text); t != "" {
				mine.Command = mine.Command || commandName.MatchString(b.Text)
				said = append(said, t)
			}
		}
	}
	if len(said)+len(mine.Pictures) > 0 {
		shorten(&mine, strings.Join(said, "\n\n"), textRunes)
		out = append(out, mine)
	}
	return out
}

func resultText(b block, at int64, index int) (string, []Picture) {
	var parts []string
	var pics []Picture
	for i, p := range blocks(b.Content) {
		if p.picture() {
			pics = append(pics, Picture{at, index, i})
		} else if p.Text != "" && !strings.HasPrefix(p.Text, "[Image: ") {
			parts = append(parts, p.Text)
		}
	}
	return strings.Join(parts, "\n"), pics
}

// toolText is a tool call in one line, and its details.
func toolText(b block) (head, detail string) {
	var in map[string]any
	_ = json.Unmarshal(b.Input, &in)
	str := func(k string) string { s, _ := in[k].(string); return s }
	for _, k := range []string{"file_path", "notebook_path", "description", "pattern", "command", "query", "url", "prompt"} {
		if head = str(k); head != "" {
			break
		}
	}
	switch b.Name {
	case "Bash", "PowerShell":
		detail = str("command")
	case "Write":
		detail = str("content")
	case "Edit":
		detail = "- " + strings.ReplaceAll(str("old_string"), "\n", "\n- ") + "\n+ " + strings.ReplaceAll(str("new_string"), "\n", "\n+ ")
	default:
		if len(in) > 0 {
			var buf bytes.Buffer
			enc := json.NewEncoder(&buf)
			enc.SetEscapeHTML(false)
			enc.SetIndent("", "  ")
			_ = enc.Encode(in)
			detail = strings.TrimSpace(buf.String())
		}
	}
	detail, _ = cut(detail, detailRunes)
	return line(head, 300), detail
}

func weigh(es []Entry) (n int) {
	for _, e := range es {
		n += len(e.Text) + len(e.Detail) + 200
	}
	return n
}

// back reads the page that ends at end (-1: the end of the file), walking from
// there to the beginning. A last line without a line break is still being
// written and waits for the next look.
func back(name string, end int64, limit int) (Page, error) {
	p := Page{Entries: []Entry{}}
	f, err := os.Open(name)
	if err != nil {
		return p, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return p, err
	}
	if end < 0 || end > st.Size() {
		end = st.Size()
	}
	var pages [][]Entry
	var rest []byte // the beginning of the text after pos, up to its first line break
	pos, count, weight, scanned := end, 0, 0, 0
	open, full := true, false
	p.Start, p.End = end, end
	for pos > 0 && !full && (scanned < scanBytes || p.Start == end) {
		n := min(int64(chunkBytes), pos)
		pos -= n
		chunk := make([]byte, n, n+int64(len(rest)))
		if _, err := f.ReadAt(chunk, pos); err != nil && err != io.EOF {
			return p, err
		}
		scanned += int(n)
		if open {
			i := bytes.LastIndexByte(chunk, '\n')
			if i < 0 {
				p.Start, p.End, end = pos, pos, pos
				continue
			}
			chunk = chunk[:i+1]
			p.End = pos + int64(i) + 1
			p.Start, end = p.End, p.End
			open = false
		}
		chunk = append(chunk, rest...)
		first := 0
		if pos > 0 { // what comes before the first break belongs to an earlier line
			i := bytes.IndexByte(chunk, '\n')
			if i < 0 || i == len(chunk)-1 {
				rest = chunk
				continue
			}
			first = i + 1
		}
		rest = slices.Clone(chunk[:first])
		stop := len(chunk)
		for stop > first && !full {
			from := first + bytes.LastIndexByte(chunk[first:stop-1], '\n') + 1
			at := pos + int64(from)
			es := entries(bytes.TrimSuffix(chunk[from:stop], []byte("\n")), at)
			if w := weigh(es); count > 0 && weight+w > pageBytes {
				full = true
				break
			} else {
				weight += w
			}
			p.Start, stop = at, from
			if len(es) > 0 {
				pages = append(pages, es)
				count += len(es)
			}
			full = count >= limit
		}
	}
	slices.Reverse(pages)
	p.Entries = append(p.Entries, slices.Concat(pages...)...)
	p.More = p.Start > 0
	return p, nil
}

// forward reads what was added after a position, whole lines only.
func forward(name string, after int64) (Page, error) {
	p := Page{Entries: []Entry{}, Start: after, End: after}
	f, err := os.Open(name)
	if err != nil {
		return p, err
	}
	defer f.Close()
	if _, err := f.Seek(after, io.SeekStart); err != nil {
		return p, fail("invalid", "after must be a position in the conversation")
	}
	lines := lineReader{bufio.NewReaderSize(f, 1<<20), after}
	weight := 0
	for {
		raw, at, whole := lines.next()
		if !whole {
			return p, nil
		}
		es := entries(raw, at)
		if w := weigh(es); len(p.Entries) > 0 && weight+w > pageBytes || at-after > scanBytes {
			p.More = true
			return p, nil
		} else {
			weight += w
		}
		p.Entries = append(p.Entries, es...)
		p.End = lines.at
	}
}

// blockAt finds one block by its place. The place must be the start of a line,
// so a request cannot read from the middle of one.
func blockAt(name string, at int64, index int) (block, error) {
	none := fail("not_found", "nothing at this place of the conversation")
	f, err := os.Open(name)
	if err != nil {
		return block{}, err
	}
	defer f.Close()
	if at > 0 {
		b := make([]byte, 1)
		if _, err := f.ReadAt(b, at-1); err != nil || b[0] != '\n' {
			return block{}, none
		}
	}
	if at < 0 {
		return block{}, none
	}
	if _, err := f.Seek(at, io.SeekStart); err != nil {
		return block{}, none
	}
	raw, _, _ := (&lineReader{bufio.NewReader(f), at}).next()
	var r row
	if json.Unmarshal(raw, &r) != nil || (r.Type != "user" && r.Type != "assistant") {
		return block{}, none
	}
	bs := blocks(r.Message.Content)
	if index < 0 || index >= len(bs) {
		return block{}, none
	}
	return bs[index], nil
}

func whole(name string, at int64, index int) (string, error) {
	b, err := blockAt(name, at, index)
	if err != nil {
		return "", err
	}
	s := b.Text
	if b.Type == "tool_result" {
		s, _ = resultText(b, at, index)
	}
	s, _ = cut(s, fullRunes)
	return s, nil
}

func pictureType(b []byte) string {
	switch {
	case bytes.HasPrefix(b, []byte("\x89PNG\r\n\x1a\n")):
		return "image/png"
	case bytes.HasPrefix(b, []byte("\xff\xd8\xff")):
		return "image/jpeg"
	case bytes.HasPrefix(b, []byte("GIF8")):
		return "image/gif"
	case len(b) > 12 && string(b[:4]) == "RIFF" && string(b[8:12]) == "WEBP":
		return "image/webp"
	}
	return ""
}

func picture(name string, p Picture) (kind, data string, err error) {
	b, err := blockAt(name, p.Offset, p.Block)
	if err != nil {
		return "", "", err
	}
	if p.Part >= 0 {
		bs := blocks(b.Content)
		if p.Part >= len(bs) {
			return "", "", fail("not_found", "no picture here")
		}
		b = bs[p.Part]
	}
	raw, derr := base64.StdEncoding.DecodeString(b.Source.Data)
	if !b.picture() || derr != nil || pictureType(raw) == "" {
		return "", "", fail("not_found", "no picture here")
	}
	if len(raw) > pictureBytes {
		return "", "", fail("invalid", "the picture is too large to show here (%d KiB)", len(raw)>>10)
	}
	return pictureType(raw), b.Source.Data, nil
}

// File is one file the session wrote or edited.
type File struct {
	Path   string `json:"path"`
	Writes int    `json:"writes"`
	Edits  int    `json:"edits"`
	At     string `json:"at"`
	Exists bool   `json:"exists"`
	Size   int64  `json:"size"`
}

func files(name string) ([]File, error) {
	f, err := os.Open(name)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	seen := map[string]*File{}
	lines := lineReader{bufio.NewReaderSize(f, 1<<20), 0}
	for {
		raw, _, more := lines.next()
		if !more {
			break
		}
		if bytes.HasPrefix(raw, []byte(`{"type":"api-request`)) || !bytes.Contains(raw, []byte(`"tool_use"`)) {
			continue
		}
		var r row
		if json.Unmarshal(raw, &r) != nil || r.Type != "assistant" || r.Side {
			continue
		}
		for _, b := range blocks(r.Message.Content) {
			if b.Type != "tool_use" || !slices.Contains([]string{"Write", "Edit", "MultiEdit", "NotebookEdit"}, b.Name) {
				continue
			}
			var in struct {
				File     text `json:"file_path"`
				Notebook text `json:"notebook_path"`
			}
			_ = json.Unmarshal(b.Input, &in)
			p := string(in.File)
			if p == "" {
				p = string(in.Notebook)
			}
			if p == "" || strings.ContainsRune(p, 0) {
				continue
			}
			if seen[p] == nil {
				seen[p] = &File{Path: p}
			}
			if b.Name == "Write" {
				seen[p].Writes++
			} else {
				seen[p].Edits++
			}
			seen[p].At = string(r.Timestamp)
		}
	}
	out := []File{}
	for _, one := range seen {
		if st, err := os.Stat(localPath(one.Path)); err == nil && st.Mode().IsRegular() {
			one.Exists, one.Size = true, st.Size()
		}
		out = append(out, *one)
	}
	slices.SortFunc(out, func(a, b File) int { return strings.Compare(b.At+b.Path, a.At+a.Path) })
	return out, nil
}

// fileText reads a file from the disk, but only one this session wrote.
func fileText(name, want string) (map[string]any, error) {
	all, err := files(name)
	if err != nil {
		return nil, err
	}
	i := slices.IndexFunc(all, func(f File) bool { return f.Path == want })
	if i < 0 {
		return nil, fail("not_found", "this session did not write that file")
	}
	if !all[i].Exists {
		return nil, fail("not_found", "the file is no longer on the disk")
	}
	f, err := os.Open(localPath(want))
	if err != nil {
		return nil, err
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, fileBytes))
	if err != nil {
		return nil, err
	}
	out := map[string]any{"path": want, "name": path.Base(strings.ReplaceAll(want, `\`, "/")), "size": all[i].Size, "cut": all[i].Size > fileBytes}
	if bytes.IndexByte(raw, 0) >= 0 || (!utf8.Valid(raw) && !utf8.Valid(raw[:max(0, len(raw)-4)])) {
		out["binary"] = true
		return out, nil
	}
	out["text"], _ = cut(string(raw), fileBytes)
	return out, nil
}
