package rv

import (
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

const (
	noteBytes = 4000 // the longest general remark
	markBytes = 2000 // the longest remark at one place
	markRefs  = 4
	pastKeep  = 3 // earlier rounds kept with an item
	// pieceBytes is how much of a picture one answer or one upload carries: as
	// base64 inside JSON it stays under the 1 MiB the core and the panel allow.
	pieceBytes = 700 << 10
	// requestBytes keeps the text for an agent under the worker's default
	// queue.prompt_max_bytes of 12000.
	requestBytes = 11000
	// answerBytes keeps a list of answers clear of the core's output limit.
	answerBytes = 700 << 10
)

var (
	projectRe = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)
	fileRe    = regexp.MustCompile(`^(before|after|marked|ref)-[a-z0-9-]+\.(png|jpg|webp)$`)
	uploadRe  = regexp.MustCompile(`^[0-9a-f]{16}$`)
)

// desk is one run of the module.
type desk struct {
	cfg   Config
	store store
}

func newDesk() (*desk, error) {
	cfg, err := loadConfig()
	if err != nil {
		return nil, err
	}
	s, err := newStore()
	return &desk{cfg, s}, err
}

// submission is what an agent hands over.
type submission struct {
	Project  string   `json:"project"`
	Kind     string   `json:"kind"`
	Title    string   `json:"title"`
	How      string   `json:"how"`
	Checked  []string `json:"checked"`
	Unseen   []string `json:"unseen"`
	Changed  []string `json:"changed"`
	Before   string   `json:"before"`
	After    string   `json:"after"`
	Next     string   `json:"next"`
	Options  []Option `json:"options"`
	Job      int64    `json:"job"`
	By       string   `json:"by"`
	Replaces int64    `json:"replaces"`
}

func (d *desk) clean(q submission) (*Item, error) {
	x := &Item{Project: q.Project, Kind: q.Kind, Title: line(q.Title, 200), Next: line(q.Next, 300), Job: q.Job, By: line(q.By, 80), Marks: []Mark{}, Options: []Option{}}
	if x.Kind == "" {
		x.Kind = "work"
	}
	if x.By == "" {
		x.By = line(os.Getenv("KOMBINAT_ACTOR"), 80)
	}
	var err error
	switch {
	case x.Kind != "work" && x.Kind != "question":
		return nil, fail("invalid", "kind must be work or question")
	case x.Title == "":
		return nil, fail("invalid", "title is empty: say in a few words what there is to look at")
	case x.Project != "" && (len(x.Project) > 60 || !projectRe.MatchString(x.Project)):
		return nil, fail("invalid", "project must be the name of a project card (small letters, digits, hyphens) or empty")
	case x.Job < 0:
		return nil, fail("invalid", "job must be the number of a worker job")
	case x.Kind == "work" && len(q.Options) > 0:
		return nil, fail("invalid", "options belong to a question")
	case len(q.Options) == 1 || len(q.Options) > 4:
		return nil, fail("invalid", "a question has 2 to 4 options, or none for a free answer")
	}
	for _, o := range q.Options {
		o = Option{line(o.Label, 80), line(o.About, 200)}
		if o.Label == "" || slices.ContainsFunc(x.Options, func(p Option) bool { return p.Label == o.Label }) {
			return nil, fail("invalid", "every option needs a label of its own")
		}
		x.Options = append(x.Options, o)
	}
	if x.How, err = block("how", q.How, noteBytes); err != nil {
		return nil, err
	}
	if x.Checked, err = lines("checked", q.Checked); err != nil {
		return nil, err
	}
	if x.Unseen, err = lines("unseen", q.Unseen); err != nil {
		return nil, err
	}
	x.Changed, err = lines("changed", q.Changed)
	return x, err
}

// submit keeps a new item, or opens an old one again with what is new.
func (d *desk) submit(q submission) (x *Item, twice bool, err error) {
	x, err = d.clean(q)
	if err != nil {
		return nil, false, err
	}
	type shot struct {
		name string
		pic  Picture
		raw  []byte
	}
	var shots []shot
	var size int64
	for _, s := range [][2]string{{"before", q.Before}, {"after", q.After}} {
		if s[1] == "" {
			continue
		}
		pic, raw, err := readPicture(s[0], s[1], d.cfg.Pictures.MaxMB)
		if err != nil {
			return nil, false, err
		}
		shots = append(shots, shot{s[0], pic, raw})
		size += int64(len(raw))
	}
	err = d.store.locked(func() error {
		all, err := d.store.all()
		if err != nil {
			return err
		}
		var old *Item
		if q.Replaces != 0 {
			if old, err = d.store.load(q.Replaces); err != nil {
				return err
			}
		} else if i := slices.IndexFunc(all, func(y *Item) bool {
			return y.active() && y.Project == x.Project && y.Kind == x.Kind && strings.EqualFold(y.Title, x.Title)
		}); i >= 0 {
			if all[i].waiting() {
				x, twice = all[i], true
				return nil
			}
			old = all[i] // the human asked for a better version, and here it is
		}
		if old != nil && old.waiting() && (len(old.Marks) > 0 || old.Draft != "") {
			return fail("conflict", "the human is writing remarks on item %d; wait for the decision", old.ID)
		}
		if err := d.store.room(all, d.cfg, size); err != nil {
			return err
		}
		x.CreatedAt, x.State, x.Round = now(), stateOpen, 1
		if old != nil {
			x.ID, x.Round, x.Past = old.ID, old.Round+1, old.Past
			if x.Job == 0 {
				x.Job = max(old.Job, old.Sent)
			}
			if old.State == stateFix {
				x.Past = append(x.Past, Round{Round: old.Round, At: old.DecidedAt, Note: old.Note, Marks: old.Marks, Before: old.Before, After: old.After, Marked: old.Marked})
				x.Past = x.Past[max(0, len(x.Past)-pastKeep):]
			}
		} else {
			n := 0
			for _, y := range all {
				if y.active() {
					n++
				}
			}
			if n >= d.cfg.Review.MaxOpen {
				return fail("conflict", "%d items wait already (review.max_open); withdraw some or wait for the human", n)
			}
			if x.ID, err = d.store.next(all); err != nil {
				return err
			}
		}
		if err := os.MkdirAll(d.store.dir(x.ID), 0o700); err != nil {
			return err
		}
		for _, s := range shots {
			pic := s.pic
			pic.File = fmt.Sprintf("%s-%d%s", s.name, x.Round, extensions[pic.Type])
			if err := write(filepath.Join(d.store.dir(x.ID), pic.File), s.raw); err != nil {
				return err
			}
			if s.name == "before" {
				x.Before = &pic
			} else {
				x.After = &pic
			}
		}
		if err := d.store.save(x); err != nil {
			return err
		}
		d.store.sweep(x)
		return nil
	})
	if err != nil || twice {
		return x, twice, err
	}
	emit("submitted", x, map[string]any{"kind": x.Kind, "round": x.Round, "pictures": len(shots)})
	return x, false, nil
}

// decide is the human's word on an item that waits.
func (d *desk) decide(id int64, what, note, answer string) (*Item, error) {
	note, err := block("the remark", note, noteBytes)
	if err != nil {
		return nil, err
	}
	if answer, err = block("the answer", answer, noteBytes); err != nil {
		return nil, err
	}
	x, err := d.store.update(id, func(x *Item) error {
		if !x.waiting() {
			return fail("conflict", "item %d does not wait for a decision (%s)", id, x.State)
		}
		switch {
		case what == "later":
			until := time.Now().Add(time.Duration(d.cfg.Review.LaterHours) * time.Hour)
			x.decide(Decision{State: stateLater, LaterUntil: until.UTC().Format(time.RFC3339)})
			return nil
		case what == "answer" && x.Kind == "question":
			if answer == "" {
				answer = note
			}
			if answer == "" {
				return fail("invalid", "the answer is empty")
			}
			x.decide(Decision{State: stateAnswered, Answer: answer})
			return nil
		case what == "accept" && x.Kind == "work":
			x.decide(Decision{State: stateAccepted, Note: note})
			return nil
		case what == "fix" && x.Kind == "work":
		default:
			return fail("invalid", "decide a work with accept, fix or later, a question with answer or later")
		}
		if note == "" && len(x.Marks) == 0 {
			return fail("invalid", "say what to correct, or mark a place on the picture")
		}
		for _, m := range x.Marks {
			if m.Text == "" && len(m.Refs) == 0 {
				return fail("invalid", "place %d is empty: write a remark, add a picture or remove it", m.N)
			}
		}
		x.Marked = d.draw(x)
		x.decide(Decision{State: stateFix, Note: note})
		x.Draft, x.Sent = "", 0
		return nil
	})
	if err != nil {
		return nil, err
	}
	d.store.sweep(x)
	emit("decided", x, map[string]any{"state": x.State, "round": x.Round, "marks": len(x.Marks)})
	return x, nil
}

// draw keeps a copy of every marked picture with the numbers on it. A picture
// that cannot be decoded here (WebP) goes without: the coordinates say the same.
func (d *desk) draw(x *Item) map[string]string {
	out := map[string]string{}
	for name, p := range map[string]*Picture{"before": x.Before, "after": x.After} {
		var here []Mark
		for _, m := range x.Marks {
			if m.Picture == name {
				here = append(here, m)
			}
		}
		if p == nil || len(here) == 0 || p.Type == "image/webp" {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(d.store.dir(x.ID), p.File))
		if err != nil {
			continue
		}
		file := fmt.Sprintf("marked-%s-%d.png", name, x.Round)
		if raw, err = marked(raw, here); err == nil && write(filepath.Join(d.store.dir(x.ID), file), raw) == nil {
			out[name] = file
		}
	}
	return out
}

// undo takes the last decision back; what the human wrote is there again.
func (d *desk) undo(id int64) (*Item, error) {
	x, err := d.store.update(id, func(x *Item) error {
		if x.Undo == nil {
			return fail("conflict", "item %d has no decision to take back", id)
		}
		if x.State == stateFix {
			x.Draft = x.Note
		}
		x.Decision, x.Undo, x.Sent, x.Marked = *x.Undo, nil, 0, nil
		return nil
	})
	if err != nil {
		return nil, err
	}
	d.store.sweep(x)
	emit("undone", x, map[string]any{"state": x.State, "round": x.Round})
	return x, nil
}

func (d *desk) withdraw(id int64) (*Item, error) {
	x, err := d.store.update(id, func(x *Item) error {
		if !x.active() {
			return fail("conflict", "item %d is decided (%s)", id, x.State)
		}
		x.Decision, x.Undo = Decision{State: stateWithdrawn, DecidedAt: now()}, nil
		return nil
	})
	if err == nil {
		emit("withdrawn", x, map[string]any{"round": x.Round})
	}
	return x, err
}

// writing guards everything the human does to an item before deciding.
func writing(x *Item) error {
	if !x.waiting() || x.Kind != "work" {
		return fail("conflict", "item %d takes no remarks now (%s, %s)", x.ID, x.Kind, x.State)
	}
	return nil
}

// mark keeps a new place (n = 0) or changes one. A place may be empty while the
// human still writes; decide refuses to send it that way.
func (d *desk) mark(id int64, m Mark) (*Item, error) {
	var err error
	if m.Text, err = block("the remark", m.Text, markBytes); err != nil {
		return nil, err
	}
	for _, v := range []float64{m.X, m.Y, m.W, m.H, m.X + m.W, m.Y + m.H} {
		if math.IsNaN(v) || v < 0 || v > 1.000001 {
			return nil, fail("invalid", "x, y, w and h are fractions of the picture, 0 to 1, and stay inside it")
		}
	}
	if len(m.Refs) > markRefs {
		return nil, fail("invalid", "a place takes at most %d pictures", markRefs)
	}
	m.Done = false
	refs := []string{}
	for _, r := range m.Refs {
		if !fileRe.MatchString(r) || !strings.HasPrefix(r, "ref-") {
			return nil, fail("invalid", "refs are names that upload gave")
		}
		if _, err := os.Stat(filepath.Join(d.store.dir(id), r)); err != nil {
			return nil, fail("not_found", "item %d has no picture %s", id, r)
		}
		if !slices.Contains(refs, r) {
			refs = append(refs, r)
		}
	}
	m.Refs = refs
	return d.store.update(id, func(x *Item) error {
		if err := writing(x); err != nil {
			return err
		}
		if m.Picture != "before" && m.Picture != "after" || m.Picture == "before" && x.Before == nil || m.Picture == "after" && x.After == nil {
			return fail("invalid", "picture must be before or after, and the item must have it")
		}
		switch {
		case m.N == 0 && len(x.Marks) >= d.cfg.Review.MaxMarks:
			return fail("invalid", "an item takes at most %d places (review.max_marks)", d.cfg.Review.MaxMarks)
		case m.N == 0:
			m.N = len(x.Marks) + 1
			x.Marks = append(x.Marks, m)
		case m.N < 1 || m.N > len(x.Marks):
			return fail("not_found", "item %d has no place %d", id, m.N)
		default:
			x.Marks[m.N-1] = m
		}
		return nil
	})
}

// unmark removes a place; the ones after it move up, so numbers have no gaps.
func (d *desk) unmark(id int64, n int) (*Item, error) {
	x, err := d.store.update(id, func(x *Item) error {
		if err := writing(x); err != nil {
			return err
		}
		if n < 1 || n > len(x.Marks) {
			return fail("not_found", "item %d has no place %d", id, n)
		}
		x.Marks = slices.Delete(x.Marks, n-1, n)
		for i := range x.Marks {
			x.Marks[i].N = i + 1
		}
		return nil
	})
	return x, err
}

// draft keeps the general remark while it is written.
func (d *desk) draft(id int64, note string) (*Item, error) {
	note, err := block("the remark", note, noteBytes)
	if err != nil {
		return nil, err
	}
	return d.store.update(id, func(x *Item) error {
		if err := writing(x); err != nil {
			return err
		}
		x.Draft = note
		return nil
	})
}

// tick marks one remark of the round before as seen to; n = 0 is the general one.
func (d *desk) tick(id int64, n int, done bool) (*Item, error) {
	return d.store.update(id, func(x *Item) error {
		if len(x.Past) == 0 {
			return fail("not_found", "item %d has no earlier remarks", id)
		}
		r := &x.Past[len(x.Past)-1]
		switch {
		case n == 0 && r.Note != "":
			r.NoteDone = done
		case n >= 1 && n <= len(r.Marks):
			r.Marks[n-1].Done = done
		default:
			return fail("not_found", "item %d has no earlier remark %d", id, n)
		}
		return nil
	})
}

// sent notes which job of the worker carries the remarks.
func (d *desk) sent(id, job int64) (*Item, error) {
	return d.store.update(id, func(x *Item) error {
		if x.State != stateFix || job < 1 {
			return fail("conflict", "item %d waits for no correction, or the job has no number", id)
		}
		x.Sent = job
		return nil
	})
}

// upload takes a reference picture piece by piece. The first piece gets a name
// to go on with; the last one is checked like every other picture.
func (d *desk) upload(id int64, name string, offset, size int64, data string) (map[string]any, error) {
	raw, err := base64.StdEncoding.DecodeString(data)
	switch {
	case err != nil || len(raw) == 0 || len(raw) > pieceBytes:
		return nil, fail("invalid", "data must be base64 of at most %d bytes", pieceBytes)
	case size < 1 || size > int64(d.cfg.Pictures.MaxMB)<<20:
		return nil, fail("invalid", "the picture is %.1f MB large; %d MB is the most (pictures.max_mb)", float64(size)/(1<<20), d.cfg.Pictures.MaxMB)
	case offset == 0 && name != "" || offset != 0 && !uploadRe.MatchString(name) || offset < 0 || offset+int64(len(raw)) > size:
		return nil, fail("invalid", "a picture comes in order: offset 0 without a name, then the rest with the name of the upload")
	}
	var out map[string]any
	err = d.store.locked(func() error {
		x, err := d.store.load(id)
		if err != nil {
			return err
		}
		if err := writing(x); err != nil {
			return err
		}
		if offset == 0 {
			b := make([]byte, 8)
			_, _ = rand.Read(b)
			name = hex.EncodeToString(b)
			all, err := d.store.all()
			if err != nil {
				return err
			}
			if err := d.store.room(all, d.cfg, size); err != nil {
				return err
			}
			// Pictures left by a removed mark or a broken upload go first.
			d.store.sweep(x)
			if n := d.loose(x); n >= 40 {
				return fail("conflict", "%d uploaded pictures belong to no place yet", n)
			}
			if err := os.MkdirAll(d.store.dir(id), 0o700); err != nil {
				return err
			}
		}
		part := filepath.Join(d.store.dir(id), ".up-"+name)
		flags := os.O_WRONLY | os.O_APPEND
		if offset == 0 {
			flags |= os.O_CREATE | os.O_EXCL
		}
		f, err := os.OpenFile(part, flags, 0o600)
		if err != nil {
			return fail("not_found", "this upload is gone; start again")
		}
		defer f.Close()
		if info, err := f.Stat(); err != nil || info.Size() != offset {
			return fail("conflict", "a piece is missing; start again")
		}
		if _, err := f.Write(raw); err != nil {
			return err
		}
		// A wrong type ends the upload with its first piece.
		at := offset + int64(len(raw))
		if at < size {
			if offset == 0 && !looksRight(raw) {
				_ = os.Remove(part)
				return fail("invalid", "not a PNG, JPEG or WebP picture")
			}
			out = map[string]any{"upload": name, "offset": at}
			return nil
		}
		defer os.Remove(part)
		whole, err := os.ReadFile(part)
		if err != nil {
			return err
		}
		pic, err := inspect(whole, d.cfg.Pictures.MaxMB)
		if err != nil {
			return err
		}
		pic.File = "ref-" + name + extensions[pic.Type]
		out = map[string]any{"ref": pic}
		return write(filepath.Join(d.store.dir(id), pic.File), whole)
	})
	return out, err
}

func looksRight(b []byte) bool {
	s := string(b[:min(len(b), 12)])
	return strings.HasPrefix(s, "\x89PNG\r\n\x1a\n") || strings.HasPrefix(s, "\xff\xd8\xff") || strings.HasPrefix(s, "RIFF") && strings.HasSuffix(s, "WEBP")
}

// loose counts uploads that no mark of x names.
func (d *desk) loose(x *Item) (n int) {
	entries, _ := os.ReadDir(d.store.dir(x.ID))
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".up-") || strings.HasPrefix(e.Name(), "ref-") && !slices.ContainsFunc(x.Marks, func(m Mark) bool { return slices.Contains(m.Refs, e.Name()) }) {
			n++
		}
	}
	return n
}

// image answers one piece of a kept picture. which is before, after or the
// name of a file of the item.
func (d *desk) image(id int64, which string, offset int64) (map[string]any, error) {
	x, err := d.store.load(id)
	if err != nil {
		return nil, err
	}
	for name, p := range map[string]*Picture{"before": x.Before, "after": x.After} {
		if which == name {
			if p == nil {
				return nil, fail("not_found", "item %d has no picture %s", id, name)
			}
			which = p.File
		}
	}
	if !fileRe.MatchString(which) {
		return nil, fail("invalid", "image needs before, after or the name of a picture of the item")
	}
	name := filepath.Join(d.store.dir(id), which)
	f, err := os.Open(name)
	if err != nil {
		return nil, fail("not_found", "item %d has no picture %s", id, which)
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if offset < 0 || offset >= info.Size() {
		return nil, fail("invalid", "offset is outside the picture")
	}
	raw := make([]byte, min(pieceBytes, info.Size()-offset))
	if _, err := f.ReadAt(raw, offset); err != nil {
		return nil, err
	}
	kind := ""
	for t, ext := range extensions {
		if strings.HasSuffix(which, ext) {
			kind = t
		}
	}
	return map[string]any{"type": kind, "data": base64.StdEncoding.EncodeToString(raw), "offset": offset, "size": info.Size(), "piece": pieceBytes,
		"paths": bothPaths(name)}, nil
}

// counts is how many items of each project wait now.
func (d *desk) counts() (map[string]int, error) {
	all, err := d.store.all()
	out := map[string]int{}
	for _, x := range all {
		if x.State == stateOpen {
			out[x.Project]++
		}
	}
	return out, err
}

// emit writes one event for the core to record. Events never hold a title, a
// remark, an answer or a path.
func emit(action string, x *Item, payload map[string]any) {
	name := os.Getenv("KOMBINAT_EVENTS")
	if name == "" {
		return
	}
	payload["item"] = x.ID
	raw, err := json.Marshal(map[string]any{"action": "review." + action, "subject": "item/" + strconv.FormatInt(x.ID, 10), "summary": fmt.Sprintf("item %d %s", x.ID, action), "payload": payload})
	if err != nil {
		return
	}
	f, err := os.OpenFile(name, os.O_WRONLY|os.O_APPEND, 0)
	if err != nil {
		return
	}
	defer f.Close()
	_, _ = f.Write(append(raw, '\n'))
}
