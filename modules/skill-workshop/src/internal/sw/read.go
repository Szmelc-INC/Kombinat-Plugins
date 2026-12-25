package sw

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unicode/utf8"
)

const (
	skillFile     = "SKILL.md"
	skillsDir     = "skills"
	syncedDir     = "synced" // skills/synced/ACCOUNT/NAME: brought by the human's account
	settingsFile  = "settings.json"
	accountPrefix = "anthropic-skills:"
	headBytes     = 16 << 10
	fileBytes     = 300 << 10
	maxProjects   = 200
	cmdExe        = "/mnt/c/Windows/System32/cmd.exe"
)

// home is one configuration directory of the agent.
type home struct {
	Name string `json:"name"` // linux, windows; more of a kind get a number
	Path string `json:"path"`
}

// homes finds the agent's directories. Names follow the configured order, also
// of directories that are missing now, so a key never moves to another home.
func homes(c Config) []home {
	dirs := slices.Clone(c.Sources.Dirs)
	if len(dirs) == 0 {
		if h, err := os.UserHomeDir(); err == nil {
			dirs = append(dirs, filepath.Join(h, ".claude"))
		}
		if c.Sources.Windows {
			if h := windowsHome(); h != "" {
				dirs = append(dirs, filepath.Join(h, ".claude"))
			}
		}
	}
	out := []home{}
	count := map[string]int{}
	for _, d := range dirs {
		name := "linux"
		if strings.HasPrefix(d, "/mnt/") {
			name = "windows"
		}
		if count[name]++; count[name] > 1 {
			name += "-" + strconv.Itoa(count[name])
		}
		if st, err := os.Stat(d); err == nil && st.IsDir() {
			out = append(out, home{name, d})
		}
	}
	return out
}

// homeFor is the named home, or the one on the same side as a path or a session.
func homeFor(c Config, name string, windows bool) (home, error) {
	all := homes(c)
	for _, h := range all {
		if h.Name == name || (name == "" && strings.HasPrefix(h.Name, "windows") == windows) {
			return h, nil
		}
	}
	if name != "" {
		return home{}, fail("not_found", "no agent directory %q; list names them", cut(name, 40))
	}
	if len(all) == 0 {
		return home{}, fail("not_found", "no Claude Code directory on this machine")
	}
	return all[0], nil
}

var drivePath = regexp.MustCompile(`^([A-Za-z]):[\\/](.*)$`)

// localPath is a path as this system sees it: C:\x under WSL is /mnt/c/x.
func localPath(p string) string {
	if m := drivePath.FindStringSubmatch(p); m != nil {
		p = "/mnt/" + strings.ToLower(m[1]) + "/" + strings.ReplaceAll(m[2], `\`, "/")
	}
	if !filepath.IsAbs(p) || strings.ContainsRune(p, 0) {
		return ""
	}
	return filepath.Clean(p)
}

// windowsHome is the profile of the Windows user under WSL, or "". Only that
// profile is looked at, never another person's.
func windowsHome() string {
	if _, err := os.Stat(cmdExe); err != nil {
		return ""
	}
	isDir := func(p string) bool { st, err := os.Stat(p); return p != "" && err == nil && st.IsDir() }
	cache := ""
	if d := os.Getenv("KOMBINAT_DATA"); d != "" {
		cache = filepath.Join(d, "windows-home.json")
		var h string
		if raw, err := os.ReadFile(cache); err == nil && json.Unmarshal(raw, &h) == nil && isDir(h) {
			return h
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, cmdExe, "/d", "/c", "echo %USERPROFILE%")
	cmd.Dir = "/mnt/c"
	out, err := cmd.Output()
	if err != nil {
		return ""
	}
	h := localPath(strings.TrimSpace(string(out)))
	if !isDir(h) {
		return ""
	}
	if raw, err := json.Marshal(h); err == nil && cache != "" {
		_ = writeFile(cache, raw)
	}
	return h
}

// writeFile replaces a file of the module's own data directory in one step.
func writeFile(path string, data []byte) error {
	f, err := os.CreateTemp(filepath.Dir(path), ".new-*") // mode 0600
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.Write(data)
	if err = errors.Join(err, f.Close()); err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}

// ---- looking without following links -----------------------------------------------

var errLink = fail("refused", "it is a link; links are not followed")

// openDir opens a directory inside r unless it is a link. Everything below is
// then reached only through the opened directory, which no path can leave.
func openDir(r *os.Root, name string) (*os.Root, error) {
	was, err := r.Lstat(name)
	if err != nil {
		return nil, err
	}
	if was.Mode()&fs.ModeSymlink != 0 {
		return nil, errLink
	}
	if !was.IsDir() {
		return nil, fail("refused", "it is not a directory")
	}
	d, err := r.OpenRoot(name)
	if err != nil {
		return nil, err
	}
	if now, err := d.Stat("."); err != nil || !os.SameFile(was, now) {
		d.Close()
		return nil, fail("refused", "it changed while it was opened")
	}
	return d, nil
}

// openPath opens a directory some levels down, none of them a link.
func openPath(r *os.Root, names ...string) (*os.Root, error) {
	d, err := openDir(r, names[0])
	if err != nil || len(names) == 1 {
		return d, err
	}
	defer d.Close()
	return openPath(d, names[1:]...)
}

// readFile reads a regular file, no part of its path a link; cut says that
// there is more than max.
func readFile(r *os.Root, name string, max int) (data []byte, info fs.FileInfo, cut bool, err error) {
	if !filepath.IsLocal(name) || filepath.Clean(name) != name {
		return nil, nil, false, fail("invalid", "not a path inside the skill")
	}
	if dir := filepath.Dir(name); dir != "." {
		d, err := openPath(r, strings.Split(dir, "/")...)
		if err != nil {
			return nil, nil, false, err
		}
		defer d.Close()
		r, name = d, filepath.Base(name)
	}
	was, err := r.Lstat(name)
	if err != nil {
		return nil, nil, false, err
	}
	if was.Mode()&fs.ModeSymlink != 0 {
		return nil, nil, false, errLink
	}
	if !was.Mode().IsRegular() {
		return nil, nil, false, fail("refused", "it is not a regular file")
	}
	// Without waiting: something else may have taken the file's place since.
	f, err := r.OpenFile(name, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, nil, false, err
	}
	defer f.Close()
	if now, err := f.Stat(); err != nil || !os.SameFile(was, now) {
		return nil, nil, false, fail("refused", "it changed while it was read")
	}
	data, err = io.ReadAll(io.LimitReader(f, int64(max)+1))
	if len(data) > max {
		data, cut = data[:max], true
	}
	return data, was, cut, err
}

// plain is a system error without the path it repeats.
func plain(err error) string {
	var p *fs.PathError
	if errors.As(err, &p) {
		return p.Err.Error()
	}
	return err.Error()
}

func missing(err error) bool { return errors.Is(err, fs.ErrNotExist) }

// plainFolder tells whether a name can stand in a key: one visible path element.
func plainFolder(name string) bool {
	return name != "" && name[0] != '.' && len(name) <= 255 && oneLine(name) == name && !strings.ContainsAny(name, `/\:`)
}

// ---- the list ----------------------------------------------------------------------

// Skill is one installed skill.
type Skill struct {
	Key         string `json:"key"`
	Source      string `json:"source"` // personal, account or project
	Home        string `json:"home,omitempty"`
	Folder      string `json:"folder"`
	Name        string `json:"name"`
	Description string `json:"description"`
	Command     string `json:"command"`
	Path        string `json:"path"`
	Problem     string `json:"problem,omitempty"`
	Note        string `json:"note,omitempty"` // it works, but a strict reader would complain
	ModifiedAt  string `json:"modified_at,omitempty"`
	Enabled     *bool  `json:"enabled,omitempty"` // of an account skill
	Project     string `json:"project,omitempty"`
	Dir         string `json:"dir,omitempty"` // the project's directory

	at []string // the directory's names below the root it is reached from
	in string   // that root
}

// open opens the skill's own directory.
func (s Skill) open() (*os.Root, error) {
	r, err := os.OpenRoot(s.in)
	if err != nil {
		return nil, err
	}
	defer r.Close()
	return openPath(r, s.at...)
}

// scan lists the skills in one directory, each made complete by fill. A
// missing directory holds none.
func scan(in string, at []string, fill func(*Skill)) (found []Skill, problem string) {
	r, err := os.OpenRoot(in)
	if err != nil {
		return nil, plain(err)
	}
	defer r.Close()
	d, err := openPath(r, at...)
	if missing(err) {
		return nil, ""
	} else if err != nil {
		return nil, strings.Join(at, "/") + ": " + plain(err)
	}
	defer d.Close()
	entries, err := fs.ReadDir(d.FS(), ".")
	if err != nil {
		return nil, plain(err)
	}
	for _, e := range entries {
		if !plainFolder(e.Name()) || (e.Name() == syncedDir && len(at) == 1) {
			continue
		}
		s := Skill{Folder: e.Name(), Name: e.Name(), in: in, at: append(slices.Clone(at), e.Name())}
		s.Path = filepath.Join(append([]string{in}, append(slices.Clone(s.at), skillFile)...)...)
		if e.Type()&fs.ModeSymlink != 0 {
			if st, err := os.Stat(filepath.Dir(s.Path)); err != nil || !st.IsDir() {
				continue
			}
			s.Problem = "the folder is a link; links are not followed"
		} else if !e.IsDir() || !s.describe(d) {
			continue
		}
		fill(&s)
		found = append(found, s)
	}
	return found, ""
}

// describe reads the head of the skill's file; false when there is no such file.
func (s *Skill) describe(parent *os.Root) bool {
	d, err := openDir(parent, s.Folder)
	if err != nil {
		s.Problem = plain(err)
		return true
	}
	defer d.Close()
	raw, info, _, err := readFile(d, skillFile, headBytes)
	if missing(err) {
		return false
	}
	if err != nil {
		s.Problem = skillFile + ": " + plain(err)
		return true
	}
	f := parseFront(string(raw))
	s.Name, s.Description, s.Problem = cut(cmp.Or(f.name, s.Folder), 2*maxName), cut(f.desc, 1024), f.why
	s.Note = f.note
	s.ModifiedAt = info.ModTime().UTC().Format(time.RFC3339)
	if info.Size() > maxSkill {
		s.Problem = "SKILL.md is larger than this module reads"
	}
	return true
}

// Listing is every skill of every source; one that cannot be read is a warning.
type Listing struct {
	Skills   []Skill  `json:"skills"`
	Homes    []home   `json:"homes"`
	Warnings []string `json:"warnings"`
}

func installed(c Config) Listing {
	l := Listing{Skills: []Skill{}, Homes: homes(c), Warnings: []string{}}
	add := func(found []Skill, where, problem string) {
		if problem != "" {
			l.Warnings = append(l.Warnings, where+": "+problem)
		}
		l.Skills = append(l.Skills, found...)
	}
	for _, h := range l.Homes {
		found, problem := scan(h.Path, []string{skillsDir}, func(s *Skill) {
			s.Source, s.Home, s.Key, s.Command = "personal", h.Name, "personal:"+h.Name+":"+s.Folder, "/"+s.Folder
		})
		add(found, h.Name, problem)
		off, why := switchedOff(h)
		if why != "" {
			add(nil, h.Name, settingsFile+": "+why)
		}
		for _, account := range folders(h.Path, skillsDir, syncedDir) {
			found, problem := scan(h.Path, []string{skillsDir, syncedDir, account}, func(s *Skill) {
				id := accountPrefix + s.Folder
				on := off[id] != "off"
				s.Source, s.Home, s.Key, s.Command, s.Enabled = "account", h.Name, "account:"+h.Name+":"+account+"/"+s.Folder, "/"+id, &on
			})
			add(found, h.Name, problem)
		}
	}
	return l
}

func folders(in string, at ...string) (names []string) {
	r, err := os.OpenRoot(in)
	if err != nil {
		return nil
	}
	defer r.Close()
	d, err := openPath(r, at...)
	if err != nil {
		return nil
	}
	defer d.Close()
	entries, _ := fs.ReadDir(d.FS(), ".")
	for _, e := range entries {
		if e.IsDir() && plainFolder(e.Name()) {
			names = append(names, e.Name())
		}
	}
	return names
}

// projects adds the skills kept in directories the agent worked in, as the
// sessions module knows them. They are only read here.
func (l *Listing) projects(all []session) {
	seen := map[string]bool{}
	for _, h := range l.Homes {
		seen[h.Path] = true
	}
	n := 0
	for _, s := range all {
		dir := localPath(s.Dir)
		if dir == "" || seen[filepath.Join(dir, ".claude")] {
			continue
		}
		seen[filepath.Join(dir, ".claude")] = true
		if n++; n > maxProjects {
			break
		}
		sum := sha256.Sum256([]byte(dir))
		found, _ := scan(dir, []string{".claude", skillsDir}, func(k *Skill) {
			k.Source, k.Key, k.Command = "project", "project:"+hex.EncodeToString(sum[:4])+":"+k.Folder, "/"+k.Folder
			k.Project, k.Dir = cut(oneLine(s.Project), 80), cut(oneLine(s.Dir), 400)
		})
		l.Skills = append(l.Skills, found...)
	}
}

// ---- one skill ---------------------------------------------------------------------

// File is one file of a skill's folder besides its SKILL.md.
type File struct {
	Path  string `json:"path"`
	Bytes int64  `json:"bytes"`
	Link  bool   `json:"link,omitempty"`
}

// listFiles walks a skill's folder without following links.
func listFiles(d *os.Root, max int) (files []File, more bool) {
	files = []File{}
	_ = fs.WalkDir(d.FS(), ".", func(p string, e fs.DirEntry, err error) error {
		if err != nil || e.IsDir() || p == skillFile {
			return nil
		}
		if len(files) == max {
			more = true
			return fs.SkipAll
		}
		f := File{Path: p, Link: !e.Type().IsRegular()}
		if info, err := e.Info(); err == nil && !f.Link {
			f.Bytes = info.Size()
		}
		files = append(files, f)
		return nil
	})
	return files, more
}

func digestOf(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func readSkill(c Config, s Skill) (map[string]any, error) {
	d, err := s.open()
	if err != nil {
		return nil, fail("refused", "%s: %s", s.Key, plain(err))
	}
	defer d.Close()
	raw, _, long, err := readFile(d, skillFile, maxSkill)
	if err != nil {
		return nil, fail("refused", "%s: %s", s.Key, plain(err))
	}
	if long || !utf8.Valid(raw) {
		return nil, fail("refused", "%s: SKILL.md is longer than %d bytes or not UTF-8 text", s.Key, maxSkill)
	}
	files, more := listFiles(d, c.Limits.Listed)
	return map[string]any{"skill": s, "text": string(raw), "sha256": digestOf(raw), "files": files, "more_files": more}, nil
}

func readOne(s Skill, name string) (map[string]any, error) {
	d, err := s.open()
	if err != nil {
		return nil, fail("refused", "%s: %s", s.Key, plain(err))
	}
	defer d.Close()
	return fileOf(d, name)
}

func fileOf(d *os.Root, name string) (map[string]any, error) {
	raw, info, long, err := readFile(d, name, fileBytes)
	if missing(err) {
		return nil, fail("not_found", "no such file in the skill")
	} else if err != nil {
		return nil, fail(cmp.Or(map[string]string{"internal": "refused"}[codeOf(err)], codeOf(err)), "%s", plain(err))
	}
	for i := 0; long && i < utf8.UTFMax && !utf8.Valid(raw); i++ {
		raw = raw[:len(raw)-1]
	}
	if !utf8.Valid(raw) || slices.Contains(raw, 0) {
		return map[string]any{"path": name, "bytes": info.Size(), "binary": true, "text": ""}, nil
	}
	return map[string]any{"path": name, "bytes": info.Size(), "binary": false, "text": string(raw), "cut": long}, nil
}
