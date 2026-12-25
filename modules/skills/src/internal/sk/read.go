package sk

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"
	"unicode/utf8"
)

const skillFile = "SKILL.md"

// maxEntries bounds how much of one source directory is looked at.
const maxEntries = 20000

// Skill is one row of the registry.
type Skill struct {
	Key         string    `json:"key"`
	Source      string    `json:"source"`
	Folder      string    `json:"folder"`
	Name        string    `json:"name"`
	Description string    `json:"description"`
	Status      string    `json:"status"`
	Valid       bool      `json:"valid"`
	Problems    []Problem `json:"problems"`
	Path        string    `json:"path"`
	Bytes       int64     `json:"bytes"`
	SHA256      string    `json:"sha256,omitempty"`
	ModifiedAt  string    `json:"modified_at,omitempty"`
}

// Source is one searched directory and what kept it from being read in full.
type Source struct {
	Name    string `json:"name"`
	Path    string `json:"path"`
	Skills  int    `json:"skills"`
	Problem string `json:"problem,omitempty"`
}

// registry is one look at every source.
type registry struct {
	cfg     Config
	sources []source
	states  map[string]string // module name → status, as the core tells it
	unknown string            // why states is empty
}

func open() (*registry, error) {
	c, sources, err := loadConfig()
	if err != nil {
		return nil, err
	}
	r := &registry{cfg: c, sources: sources}
	if c.Sources.Modules {
		if r.states, err = moduleStates(); err != nil {
			r.unknown = err.Error()
		}
	}
	return r, nil
}

// all reads every source. What cannot be read is reported and skipped.
func (r *registry) all() ([]Skill, []Source) {
	skills, sources := []Skill{}, []Source{}
	seen := map[string]string{}
	for _, s := range r.sources {
		out := Source{Name: s.Name, Path: s.Path}
		if real, err := filepath.EvalSymlinks(s.Path); err == nil {
			if other, twice := seen[real]; twice {
				out.Problem = "the same directory as " + other
				sources = append(sources, out)
				continue
			}
			seen[real] = s.Name
		}
		found, problem := r.scan(s)
		out.Skills, out.Problem = len(found), problem
		skills, sources = append(skills, found...), append(sources, out)
	}
	return skills, sources
}

func (r *registry) scan(s source) (found []Skill, problem string) {
	root, err := openSource(s)
	if err != nil {
		return nil, err.Error()
	}
	defer root.Close()
	dir, err := root.Open(".")
	if err != nil {
		return nil, plain(err)
	}
	defer dir.Close()
	entries, err := dir.ReadDir(maxEntries + 1)
	if err != nil && !errors.Is(err, io.EOF) {
		return nil, plain(err)
	}
	if len(entries) > maxEntries {
		problem = fmt.Sprintf("more than %d entries; the rest is not looked at", maxEntries)
		entries = entries[:maxEntries]
	}
	slices.SortFunc(entries, func(a, b fs.DirEntry) int { return cmp.Compare(a.Name(), b.Name()) })
	for _, e := range entries {
		if !plainFolder(e.Name()) {
			if e.IsDir() {
				problem = "folders with unusual names are left out"
			}
			continue
		}
		sk, _, ok := r.load(root, s, e.Name())
		if !ok {
			continue
		}
		if len(found) == r.cfg.Limits.Skills {
			problem = fmt.Sprintf("more than %d skills (limits.skills); the rest is left out", len(found))
			break
		}
		found = append(found, sk)
	}
	return found, problem
}

func openSource(s source) (*os.Root, error) {
	if s.Path == "" {
		return nil, errors.New("the modules directory is known only to a run that starts in the module's own directory")
	}
	root, err := os.OpenRoot(s.Path)
	if err != nil {
		return nil, errors.New(plain(err))
	}
	return root, nil
}

// plainFolder tells whether a name can stand in a key: one visible path element.
func plainFolder(name string) bool {
	return name != "" && name[0] != '.' && len(name) <= 255 && utf8.ValidString(name) && oneLine(name) == name && !strings.ContainsAny(name, `/\:`)
}

// load reads one skill and its exact bytes. ok is false when the folder holds
// no skill at all. Links are refused, never followed: the operator chose the
// source directory, not what a link in it points to.
func (r *registry) load(root *os.Root, s source, folder string) (sk Skill, data []byte, ok bool) {
	sk = Skill{Key: s.Name + ":" + folder, Source: s.Name, Folder: folder, Name: folder, Status: "ready",
		Problems: []Problem{}, Path: filepath.Join(s.Path, folder, skillFile)}
	if s.Name == moduleSource {
		sk.Status = cmp.Or(r.states[folder], "unknown")
	}
	broken := func(code, format string, a ...any) (Skill, []byte, bool) {
		sk.Problems = append(sk.Problems, Problem{Code: code, Message: fmt.Sprintf(format, a...)})
		return sk, nil, true
	}
	info, err := root.Lstat(folder)
	if err != nil {
		return sk, nil, false
	}
	if info.Mode()&fs.ModeSymlink != 0 {
		if to, err := os.Stat(filepath.Join(s.Path, folder)); err != nil || !to.IsDir() {
			return sk, nil, false
		}
		return broken("link", "the folder is a link; links are not followed")
	}
	if !info.IsDir() {
		return sk, nil, false
	}
	name := filepath.Join(folder, skillFile)
	info, err = root.Lstat(name)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		if _, err := root.Lstat(filepath.Join(folder, "module.json")); s.Name != moduleSource || err != nil {
			return sk, nil, false
		}
		return broken("missing", "the module has no %s", skillFile)
	case err != nil:
		return broken("unreadable", "%s", plain(err))
	case info.Mode()&fs.ModeSymlink != 0:
		return broken("link", "%s is a link; links are not followed", skillFile)
	case !info.Mode().IsRegular():
		return broken("unreadable", "%s is not a regular file", skillFile)
	}
	// Without waiting: something else may have taken the file's place since.
	f, err := root.OpenFile(name, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return broken("unreadable", "%s", plain(err))
	}
	defer f.Close()
	now, err := f.Stat()
	if err != nil || !os.SameFile(info, now) || !now.Mode().IsRegular() {
		return broken("unreadable", "%s changed while it was read", skillFile)
	}
	sk.Bytes, sk.ModifiedAt = now.Size(), now.ModTime().UTC().Format(time.RFC3339)
	max := int64(r.cfg.Limits.SkillBytes)
	data, err = io.ReadAll(io.LimitReader(f, max+1))
	if err != nil {
		return broken("unreadable", "%s", plain(err))
	}
	if int64(len(data)) > max {
		return broken("too_large", "%s is larger than %d bytes (limits.skill_bytes)", skillFile, max)
	}
	sum := sha256.Sum256(data)
	sk.Bytes, sk.SHA256 = int64(len(data)), hex.EncodeToString(sum[:])
	title, description, problems := front(string(data))
	sk.Problems = append(sk.Problems, problems...)
	sk.Name, sk.Description = cmp.Or(title, folder), description
	sk.Valid = title != "" && description != ""
	if title != "" && title != folder {
		sk.Problems = append(sk.Problems, Problem{Code: "name_folder", Message: "the name differs from the folder's name"})
	}
	if !utf8.Valid(data) {
		sk.Problems = append(sk.Problems, Problem{Code: "encoding", Message: "the file is not UTF-8 text"})
	}
	return sk, data, true
}

// find is the skill with this key, or with this folder or name when only one has it.
func (r *registry) find(key string) (Skill, []byte, error) {
	from, folder, full := strings.Cut(key, ":")
	if !full {
		all, _ := r.all()
		var keys []string
		for _, s := range all {
			if s.Folder == key || s.Name == key {
				keys = append(keys, s.Key)
			}
		}
		if len(keys) == 0 {
			return Skill{}, nil, fail("not_found", "no skill %q; list shows the keys", key)
		}
		if len(keys) > 1 {
			return Skill{}, nil, fail("invalid", "%q is ambiguous: %s", key, strings.Join(keys[:min(len(keys), 10)], ", "))
		}
		from, folder, _ = strings.Cut(keys[0], ":")
	}
	if !plainFolder(folder) {
		return Skill{}, nil, fail("invalid", "a key is SOURCE:FOLDER as list shows it")
	}
	for _, s := range r.sources {
		if s.Name != from {
			continue
		}
		root, err := openSource(s)
		if err != nil {
			return Skill{}, nil, fail("refused", "source %s: %v", from, err)
		}
		defer root.Close()
		sk, data, ok := r.load(root, s, folder)
		if !ok {
			break
		}
		if data == nil {
			return sk, nil, fail("refused", "%s: %s", sk.Key, sk.Problems[len(sk.Problems)-1].Message)
		}
		return sk, data, nil
	}
	return Skill{}, nil, fail("not_found", "no skill %q; list shows the keys", key)
}

// plain is a system error without the path it repeats.
func plain(err error) string {
	var p *fs.PathError
	if errors.As(err, &p) {
		return p.Err.Error()
	}
	return err.Error()
}

// moduleStates asks the core over the module bus which modules run.
func moduleStates() (map[string]string, error) {
	sock := os.Getenv("KOMBINAT_BUS")
	if sock == "" {
		return nil, errors.New("the core did not tell which modules are on: the module needs the modules.call grant")
	}
	c := &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", sock)
	}}}
	res, err := c.Get("http://bus/modules")
	if err != nil {
		return nil, fmt.Errorf("module bus: %w", err)
	}
	defer res.Body.Close()
	var doc struct {
		OK    bool   `json:"ok"`
		Error string `json:"error"`
		Data  []struct {
			Name   string `json:"name"`
			Status string `json:"status"`
		} `json:"data"`
	}
	if err := json.NewDecoder(io.LimitReader(res.Body, 8<<20)).Decode(&doc); err != nil {
		return nil, fmt.Errorf("module bus: bad answer: %w", err)
	}
	if !doc.OK {
		return nil, fmt.Errorf("module bus: %s", doc.Error)
	}
	states := map[string]string{}
	for _, m := range doc.Data {
		states[m.Name] = m.Status
	}
	return states, nil
}
