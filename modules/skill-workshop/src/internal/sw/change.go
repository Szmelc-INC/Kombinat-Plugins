package sw

import (
	"bytes"
	"cmp"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"time"
)

// Everything that changes an agent's directory is here. New versions are built
// in trashDir and moved into place by a rename; what they replace is moved to
// trashDir, which lies beside skills/, because the agent would load anything
// left inside it.
const trashDir = "skills-trash"

// locked runs one change at a time.
func locked(fn func() error) error {
	dir := os.Getenv("KOMBINAT_DATA")
	if dir == "" {
		return fail("config", "KOMBINAT_DATA must name the module's data directory: run through kombinat")
	}
	f, err := os.OpenFile(filepath.Join(dir, ".lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return err
	}
	defer f.Close()
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		return err
	}
	return fn()
}

// ---- reading a skill from a folder --------------------------------------------------

type blob struct {
	path string
	mode fs.FileMode
	data []byte
}

// Candidate is a skill in a folder on this machine that could be installed.
type Candidate struct {
	Path        string   `json:"path"`
	Name        string   `json:"name"`
	Description string   `json:"description"`
	Problem     string   `json:"problem,omitempty"`
	Note        string   `json:"note,omitempty"`
	Text        string   `json:"text,omitempty"`
	SHA256      string   `json:"sha256,omitempty"`
	Files       []File   `json:"files"`
	LeftOut     []string `json:"left_out"`
	Home        string   `json:"home,omitempty"`
	Exists      bool     `json:"exists"`
	Added       []string `json:"added"`
	Changed     []string `json:"changed"`
	Removed     []string `json:"removed"`

	blobs []blob
	front front
}

var junk = regexp.MustCompile(`(^|/)(\.git|__pycache__|node_modules)(/|$)|\.pyc$`)

// load reads the whole folder once, so what is hashed, shown and written is the same.
func load(c Config, dir string) (*Candidate, error) {
	d, err := os.OpenRoot(dir)
	if err != nil {
		return nil, fail("not_found", "%s: %s", dir, plain(err))
	}
	defer d.Close()
	k := &Candidate{Path: dir, Name: filepath.Base(dir), Files: []File{}, LeftOut: []string{}, Added: []string{}, Changed: []string{}, Removed: []string{}}
	total := 0
	err = fs.WalkDir(d.FS(), ".", func(p string, e fs.DirEntry, err error) error {
		switch {
		case err != nil:
			return err
		case p != "." && junk.MatchString(p):
			k.LeftOut = append(k.LeftOut, p)
			if e.IsDir() {
				return fs.SkipDir
			}
			return nil
		case e.IsDir():
			return nil
		case !e.Type().IsRegular() || strings.ContainsRune(p, '\\') || oneLine(p) != p:
			k.LeftOut = append(k.LeftOut, p)
			return nil
		case len(k.blobs) > c.Limits.Files:
			return fail("invalid", "%s holds more than %d files (limits.files)", dir, c.Limits.Files)
		}
		raw, info, long, err := readFile(d, p, c.Limits.Megas<<20-total)
		if err != nil {
			return fmt.Errorf("%s: %w", p, err)
		}
		if total += len(raw); long {
			return fail("invalid", "%s holds more than %d MB (limits.megabytes)", dir, c.Limits.Megas)
		}
		k.blobs = append(k.blobs, blob{p, info.Mode(), raw})
		if p == skillFile {
			k.Text = string(raw)
		} else {
			k.Files = append(k.Files, File{Path: p, Bytes: int64(len(raw))})
		}
		return nil
	})
	if err != nil {
		if codeOf(err) == "internal" {
			err = fail("refused", "%s: %s", dir, plain(err))
		}
		return nil, err
	}
	if k.Text == "" {
		return nil, fail("not_found", "%s has no %s", dir, skillFile)
	}
	if k.front, err = checkSkill(k.Text); err != nil {
		k.Problem = err.Error()
	}
	k.Note = k.front.note
	k.Name, k.Description = cut(cmp.Or(k.front.name, k.Name), 2*maxName), cut(k.front.desc, 1024)
	if len(k.Text) > maxSkill {
		k.Text = ""
	}
	sum := sha256.New()
	for _, b := range k.blobs {
		fmt.Fprintf(sum, "%s\x00%d\x00", b.path, len(b.data))
		sum.Write(b.data)
	}
	k.SHA256 = hex.EncodeToString(sum.Sum(nil))
	return k, nil
}

// compare says what installing would do to a skill of that name.
func (k *Candidate) compare(h home) {
	k.Home = h.Name
	if k.Problem != "" {
		return
	}
	r, err := os.OpenRoot(h.Path)
	if err != nil {
		return
	}
	defer r.Close()
	if _, err := r.Lstat(skillsDir + "/" + k.Name); err != nil {
		return
	}
	k.Exists = true
	d, err := openPath(r, skillsDir, k.Name)
	if err != nil {
		return
	}
	defer d.Close()
	old, _ := listFiles(d, 10000)
	old = append(old, File{Path: skillFile})
	for _, b := range k.blobs {
		if !slices.ContainsFunc(old, func(f File) bool { return f.Path == b.path }) {
			k.Added = append(k.Added, b.path)
		} else if raw, _, long, err := readFile(d, b.path, len(b.data)); err != nil || long || !bytes.Equal(raw, b.data) {
			k.Changed = append(k.Changed, b.path)
		}
	}
	for _, f := range old {
		if !slices.ContainsFunc(k.blobs, func(b blob) bool { return b.path == f.Path }) {
			k.Removed = append(k.Removed, f.Path)
		}
	}
}

// look reads the skill in a folder, or those in its subfolders. Text and file
// lists come only with a single skill: many would not fit one answer.
func look(c Config, dir, side string) (map[string]any, error) {
	from := localPath(strings.TrimSpace(dir))
	if from == "" {
		return nil, fail("invalid", "the folder must be an absolute path")
	}
	h, err := homeFor(c, side, strings.HasPrefix(from, "/mnt/"))
	if err != nil {
		return nil, err
	}
	if k, err := load(c, from); err == nil {
		k.compare(h)
		return map[string]any{"skills": []*Candidate{k}, "single": true}, nil
	} else if codeOf(err) != "not_found" {
		return nil, err
	}
	entries, err := os.ReadDir(from)
	if err != nil {
		return nil, fail("not_found", "%s: %s", from, plain(err))
	}
	found, skipped := []*Candidate{}, []string{}
	for _, e := range entries {
		if !e.IsDir() || !plainFolder(e.Name()) || len(found) == c.Limits.Listed {
			continue
		}
		r, err := os.OpenRoot(filepath.Join(from, e.Name()))
		if err != nil {
			continue
		}
		raw, _, _, err := readFile(r, skillFile, headBytes)
		r.Close()
		if missing(err) {
			continue
		} else if err != nil {
			skipped = append(skipped, e.Name()+": "+plain(err))
			continue
		}
		f := parseFront(string(raw))
		found = append(found, &Candidate{Path: filepath.Join(from, e.Name()), Name: cut(cmp.Or(f.name, e.Name()), 2*maxName), Description: cut(f.desc, 1024),
			Problem: f.why, Note: f.note, Files: []File{}, LeftOut: []string{}, Added: []string{}, Changed: []string{}, Removed: []string{}})
	}
	if len(found)+len(skipped) == 0 {
		return nil, fail("not_found", "no %s in %s or in its folders", skillFile, from)
	}
	return map[string]any{"skills": found, "single": false, "skipped": skipped}, nil
}

// ---- putting in place -----------------------------------------------------------------

// workdirs opens a home for a change and makes sure that skills/ and the trash
// are real directories in it.
func workdirs(h home) (*os.Root, error) {
	r, err := os.OpenRoot(h.Path)
	if err != nil {
		return nil, fail("refused", "%s: %s", h.Path, plain(err))
	}
	for _, name := range []string{skillsDir, trashDir} {
		if err := r.Mkdir(name, 0o755); err != nil && !errors.Is(err, fs.ErrExist) {
			r.Close()
			return nil, fail("refused", "%s/%s: %s", h.Path, name, plain(err))
		}
		d, err := openDir(r, name)
		if err != nil {
			r.Close()
			return nil, fail("refused", "%s/%s: %s", h.Path, name, plain(err))
		}
		d.Close()
	}
	return r, nil
}

func stamp() string { return time.Now().UTC().Format(time.RFC3339) }

// put installs a skill made of blobs. An installed one of that name stays,
// unless replace is given: then it goes to the trash as a whole.
func put(h home, name string, blobs []blob, replace bool) (trashed string, err error) {
	r, err := workdirs(h)
	if err != nil {
		return "", err
	}
	defer r.Close()
	target := skillsDir + "/" + name
	exists, err := present(r, target)
	if err != nil {
		return "", err
	}
	if exists && !replace {
		return "", fail("conflict", "%s already has a skill named %s; nothing was changed", h.Name, name)
	}
	var random [6]byte
	_, _ = rand.Read(random[:])
	building := trashDir + "/.new-" + hex.EncodeToString(random[:])
	defer func() { _ = r.RemoveAll(building) }()
	if err := r.Mkdir(building, 0o755); err != nil {
		return "", err
	}
	for _, b := range blobs {
		to := building + "/" + b.path
		if err := r.MkdirAll(path.Dir(to), 0o755); err != nil {
			return "", err
		}
		if err := r.WriteFile(to, b.data, 0o644|b.mode&0o111); err != nil {
			return "", err
		}
	}
	return swap(r, h, building, name, exists)
}

// swap moves a finished folder into place; what was there goes to the trash,
// and comes back when the move fails.
func swap(r *os.Root, h home, from, name string, exists bool) (trashed string, err error) {
	if exists {
		if trashed, err = discard(r, h, name, "replaced"); err != nil {
			return "", err
		}
	}
	if err := r.Rename(from, skillsDir+"/"+name); err != nil {
		if exists {
			id := strings.TrimPrefix(trashed, h.Name+":")
			if back := r.Rename(trashDir+"/"+id+"/skill", skillsDir+"/"+name); back != nil {
				return "", fmt.Errorf("the new version could not be put in place (%s), and the old one is in the trash as %s", plain(err), trashed)
			}
			_ = r.RemoveAll(trashDir + "/" + id)
		}
		return "", fail("refused", "the skill could not be put in place: %s", plain(err))
	}
	return trashed, nil
}

func present(r *os.Root, target string) (bool, error) {
	info, err := r.Lstat(target)
	if missing(err) {
		return false, nil
	} else if err != nil {
		return false, err
	}
	if !info.IsDir() {
		return true, fail("refused", "%s is a link or a file, not a skill's folder; nothing was changed", target)
	}
	return true, nil
}

// ---- trash ----------------------------------------------------------------------------

// Trashed is one entry of the trash: a whole skill, or, when it was edited,
// the earlier SKILL.md alone.
type Trashed struct {
	ID          string `json:"id"`
	Home        string `json:"home"`
	Folder      string `json:"folder"`
	Action      string `json:"action"` // removed, replaced or edited
	At          string `json:"at"`
	Name        string `json:"name"`
	Description string `json:"description"`
	Path        string `json:"path"`
}

// entry makes an empty trash entry and names it.
func entry(r *os.Root, folder, action string) (id string, err error) {
	base := time.Now().UTC().Format("20060102-150405") + "-" + folder
	id = base
	for n := 2; ; n++ {
		if err = r.Mkdir(trashDir+"/"+id, 0o755); !errors.Is(err, fs.ErrExist) || n > 99 {
			break
		}
		id = fmt.Sprintf("%s-%d", base, n)
	}
	if err != nil {
		return "", err
	}
	raw, _ := json.Marshal(map[string]string{"folder": folder, "action": action, "at": stamp()})
	return id, r.WriteFile(trashDir+"/"+id+"/trash.json", raw, 0o644)
}

func discard(r *os.Root, h home, folder, action string) (string, error) {
	id, err := entry(r, folder, action)
	if err == nil {
		err = r.Rename(skillsDir+"/"+folder, trashDir+"/"+id+"/skill")
	}
	if err != nil {
		if id != "" {
			_ = r.RemoveAll(trashDir + "/" + id)
		}
		return "", fail("refused", "%s could not be moved to the trash: %s", folder, plain(err))
	}
	return h.Name + ":" + id, nil
}

func trash(c Config) []Trashed {
	out := []Trashed{}
	for _, h := range homes(c) {
		for _, id := range folders(h.Path, trashDir) {
			r, err := os.OpenRoot(h.Path)
			if err != nil {
				break
			}
			if t, ok := readTrash(r, h, id); ok {
				out = append(out, t)
			}
			r.Close()
		}
	}
	slices.SortStableFunc(out, func(a, b Trashed) int { return cmp.Compare(b.At, a.At) })
	return out
}

func readTrash(r *os.Root, h home, id string) (t Trashed, ok bool) {
	d, err := openPath(r, trashDir, id)
	if err != nil {
		return t, false
	}
	defer d.Close()
	raw, _, _, err := readFile(d, "trash.json", 4096)
	if err != nil || json.Unmarshal(raw, &t) != nil || !plainFolder(t.Folder) {
		return t, false
	}
	if s, err := d.Lstat("skill"); err != nil || !s.IsDir() {
		return t, false
	}
	// A skill without a readable text was removed like any other and can come back.
	head, _, _, _ := readFile(d, "skill/"+skillFile, headBytes)
	f := parseFront(string(head))
	t.ID, t.Home, t.Path = h.Name+":"+id, h.Name, filepath.Join(h.Path, trashDir, id, "skill")
	t.Name, t.Description = cut(cmp.Or(f.name, t.Folder), 2*maxName), cut(f.desc, 1024)
	t.Action, t.At = line(t.Action, 20), line(t.At, 40)
	return t, true
}

// restore puts an entry of the trash back where it was.
func restore(c Config, id string, replace bool) (t Trashed, trashed string, err error) {
	all := trash(c)
	i := slices.IndexFunc(all, func(t Trashed) bool { return t.ID == id })
	if i < 0 {
		return t, "", fail("not_found", "nothing in the trash is named %q", cut(oneLine(id), 200))
	}
	t = all[i]
	h, err := homeFor(c, t.Home, false)
	if err != nil {
		return t, "", err
	}
	r, err := workdirs(h)
	if err != nil {
		return t, "", err
	}
	defer r.Close()
	place := trashDir + "/" + strings.TrimPrefix(id, h.Name+":")
	exists, err := present(r, skillsDir+"/"+t.Folder)
	if err != nil {
		return t, "", err
	}
	if t.Action == "edited" {
		if !exists {
			return t, "", fail("conflict", "this is an earlier text of %s, which is no longer installed", t.Folder)
		}
		raw, _, _, err := readFile(r, place+"/skill/"+skillFile, maxSkill)
		if err != nil {
			return t, "", err
		}
		if trashed, err = rewrite(r, h, t.Folder, raw, ""); err != nil {
			return t, "", err
		}
	} else {
		if exists && !replace {
			return t, "", fail("conflict", "%s already has a skill named %s; nothing was changed", h.Name, t.Folder)
		}
		if trashed, err = swap(r, h, place+"/skill", t.Folder, exists); err != nil {
			return t, "", err
		}
	}
	return t, trashed, r.RemoveAll(place)
}

// ---- edit and switch ------------------------------------------------------------------

// rewrite replaces a skill's SKILL.md; the earlier text goes to the trash.
// want is the sum of the text the human started from; "" skips the comparison.
func rewrite(r *os.Root, h home, folder string, text []byte, want string) (trashed string, err error) {
	d, err := openPath(r, skillsDir, folder)
	if err != nil {
		return "", fail("refused", "%s: %s", folder, plain(err))
	}
	defer d.Close()
	old, info, long, err := readFile(d, skillFile, maxSkill)
	if err != nil || long {
		return "", fail("refused", "%s: its SKILL.md cannot be read in full", folder)
	}
	if want != "" && digestOf(old) != want {
		return "", fail("conflict", "%s was changed by somebody else meanwhile; nothing was saved", folder)
	}
	if bytes.Equal(old, text) {
		return "", nil
	}
	id, err := entry(r, folder, "edited")
	if err == nil {
		err = r.MkdirAll(trashDir+"/"+id+"/skill", 0o755)
	}
	if err == nil {
		err = r.WriteFile(trashDir+"/"+id+"/skill/"+skillFile, old, info.Mode().Perm())
	}
	if err == nil {
		err = replaceFile(d, skillFile, text, info.Mode().Perm())
	}
	if err != nil {
		if id != "" {
			_ = r.RemoveAll(trashDir + "/" + id)
		}
		return "", fail("refused", "%s was not saved: %s", folder, plain(err))
	}
	return h.Name + ":" + id, nil
}

// replaceFile writes beside a file and moves over it.
func replaceFile(d *os.Root, name string, data []byte, mode fs.FileMode) error {
	next := "." + name + ".new"
	_ = d.Remove(next)
	f, err := d.OpenFile(next, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
	if err != nil {
		return err
	}
	_, err = f.Write(data)
	if err = errors.Join(err, f.Close()); err == nil {
		err = d.Rename(next, name)
	}
	if err != nil {
		_ = d.Remove(next)
	}
	return err
}

// member is one key of a JSON object with its value as it was written.
type member struct {
	key string
	raw json.RawMessage
}

// members reads a JSON object and keeps its order, so a change of one key
// leaves the others as their owner wrote them.
func members(raw []byte) ([]member, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	if t, err := dec.Token(); err != nil || t != json.Delim('{') {
		return nil, errors.New("not a JSON object")
	}
	var out []member
	for dec.More() {
		t, err := dec.Token()
		key, ok := t.(string)
		if err != nil || !ok {
			return nil, errors.New("not a JSON object")
		}
		m := member{key: key}
		if err := dec.Decode(&m.raw); err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	if _, err := dec.Token(); err != nil {
		return nil, err
	}
	if dec.More() {
		return nil, errors.New("more than one JSON object")
	}
	return out, nil
}

func object(ms []member, indent string) []byte {
	if len(ms) == 0 {
		return []byte("{}")
	}
	var b bytes.Buffer
	for i, m := range ms {
		b.WriteString(map[bool]string{true: "{\n", false: ",\n"}[i == 0])
		key, _ := json.Marshal(m.key)
		b.WriteString(indent + "  ")
		b.Write(key)
		b.WriteString(": ")
		b.Write(m.raw)
	}
	b.WriteString("\n" + indent + "}")
	return b.Bytes()
}

const overrides = "skillOverrides"

// settings reads the home's settings.json and the skill switches in it.
func settings(r *os.Root) (all, off []member, raw []byte, mode fs.FileMode, err error) {
	raw, info, long, err := readFile(r, settingsFile, 4<<20)
	if missing(err) {
		return nil, nil, nil, 0o600, nil
	} else if err != nil {
		return nil, nil, nil, 0, err
	} else if long {
		return nil, nil, nil, 0, errors.New("too large")
	}
	if all, err = members(raw); err != nil {
		return nil, nil, nil, 0, errors.New("not readable as JSON")
	}
	if i := slices.IndexFunc(all, func(m member) bool { return m.key == overrides }); i >= 0 {
		if off, err = members(all[i].raw); err != nil {
			return nil, nil, nil, 0, errors.New(overrides + " is not an object")
		}
	}
	return all, off, raw, info.Mode().Perm(), nil
}

func switchedOff(h home) (state map[string]string, why string) {
	r, err := os.OpenRoot(h.Path)
	if err != nil {
		return nil, plain(err)
	}
	defer r.Close()
	_, off, _, _, err := settings(r)
	if err != nil {
		return nil, plain(err)
	}
	state = map[string]string{}
	for _, m := range off {
		var s string
		_ = json.Unmarshal(m.raw, &s)
		state[m.key] = s
	}
	return state, ""
}

// flip turns an account skill on or off for new sessions. Only skillOverrides
// changes in settings.json; the file before it stays as a copy.
func flip(h home, folder string, on bool) error {
	r, err := os.OpenRoot(h.Path)
	if err != nil {
		return fail("refused", "%s: %s", h.Path, plain(err))
	}
	defer r.Close()
	all, off, raw, mode, err := settings(r)
	if err != nil {
		return fail("refused", "%s: %s; nothing was changed", settingsFile, plain(err))
	}
	id := accountPrefix + folder
	off = slices.DeleteFunc(off, func(m member) bool { return m.key == id })
	if !on {
		off = append(off, member{id, json.RawMessage(`"off"`)})
	}
	if i := slices.IndexFunc(all, func(m member) bool { return m.key == overrides }); i >= 0 {
		all[i].raw = object(off, "  ")
	} else {
		all = append(all, member{overrides, object(off, "  ")})
	}
	next := append(object(all, ""), '\n')
	if !json.Valid(next) {
		return errors.New("the new settings would not be JSON; nothing was changed")
	}
	if raw != nil {
		if err := replaceFile(r, settingsFile+".before-skill-workshop", raw, mode); err != nil {
			return fail("refused", "%s: %s; nothing was changed", settingsFile, plain(err))
		}
	}
	return replaceFile(r, settingsFile, next, mode)
}
