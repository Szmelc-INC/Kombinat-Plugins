package pj

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"time"
)

// Project is a name with the card in force, a proposal, and the next step.
type Project struct {
	Name    string `json:"name"`
	Live    *Card  `json:"live"`
	LiveAt  string `json:"live_at,omitempty"`
	Draft   *Card  `json:"draft"`
	DraftBy string `json:"draft_by,omitempty"`
	DraftAt string `json:"draft_at,omitempty"`
	Next    string `json:"next"`
	NextBy  string `json:"next_by,omitempty"`
	NextAt  string `json:"next_at,omitempty"`
}

// View is a project as it is shown: title, about and shape come from the card
// in force, else from the proposal.
type View struct {
	*Project
	Title string `json:"title"`
	About string `json:"about"`
	Shape string `json:"shape"`
	Stamp string `json:"stamp,omitempty"` // names the proposal; confirm and reject take it
}

func (p *Project) view() View {
	c := p.Live
	if c == nil {
		c = p.Draft
	}
	return View{p, c.Title, c.About, c.Shape, p.Draft.stamp()}
}

type store struct{ dir string }

func newStore() (store, error) {
	d := os.Getenv("KOMBINAT_DATA")
	if d == "" {
		return store{}, fail("config", "KOMBINAT_DATA must name the module's data directory: run through kombinat")
	}
	return store{d}, os.MkdirAll(d, 0o700)
}

func (s store) file() string { return filepath.Join(s.dir, "projects.json") }

// load reads all projects by name. A file that cannot be read is an error and
// never "no projects": closed folders would open silently.
func (s store) load() (map[string]*Project, error) {
	all := map[string]*Project{}
	raw, err := os.ReadFile(s.file())
	if errors.Is(err, os.ErrNotExist) {
		return all, nil
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(raw, &all); err != nil {
		return nil, fmt.Errorf("%s cannot be read: %v", s.file(), err)
	}
	for name, p := range all {
		if p == nil || p.Name != name || p.Live == nil && p.Draft == nil {
			return nil, fmt.Errorf("%s: %q is damaged", s.file(), name)
		}
	}
	return all, nil
}

func sorted(all map[string]*Project) []*Project {
	out := make([]*Project, 0, len(all))
	for _, p := range all {
		out = append(out, p)
	}
	sort.Slice(out, func(a, b int) bool {
		x, y := strings.ToLower(out[a].view().Title), strings.ToLower(out[b].view().Title)
		return x < y || x == y && out[a].Name < out[b].Name
	})
	return out
}

// update changes the projects under a lock and saves them in one step.
func (s store) update(fn func(all map[string]*Project) error) error {
	f, err := os.OpenFile(filepath.Join(s.dir, ".lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return err
	}
	defer f.Close()
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		return err
	}
	all, err := s.load()
	if err != nil {
		return err
	}
	if err := fn(all); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(all, "", " ")
	if err != nil {
		return err
	}
	n, err := os.CreateTemp(s.dir, ".new-*") // mode 0600
	if err != nil {
		return err
	}
	defer os.Remove(n.Name())
	_, err = n.Write(append(raw, '\n'))
	if err = errors.Join(err, n.Close()); err != nil {
		return err
	}
	return os.Rename(n.Name(), s.file())
}

func now() string { return time.Now().UTC().Format(time.RFC3339) }

// emit writes one event for the core to record. Events never hold a word of a card.
func emit(action, name, summary string) {
	file := os.Getenv("KOMBINAT_EVENTS")
	if file == "" {
		return
	}
	raw, err := json.Marshal(map[string]any{"action": "projects." + action, "subject": "project/" + name, "summary": summary, "payload": map[string]any{"project": name}})
	if err != nil {
		return
	}
	f, err := os.OpenFile(file, os.O_WRONLY|os.O_APPEND, 0)
	if err != nil {
		return
	}
	defer f.Close()
	_, _ = f.Write(append(raw, '\n'))
}
