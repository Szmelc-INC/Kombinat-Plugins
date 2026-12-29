package ses

import (
	"cmp"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"syscall"
	"time"
)

// gone is a conversation that was open at one look and closed at the next. A
// closed window and a restarted computer look the same from here, so nothing
// says which it was.
type gone struct {
	ID         string    `json:"id"`
	Title      string    `json:"title"`
	Project    string    `json:"project"`
	Dir        string    `json:"dir"`
	Host       string    `json:"host"`
	LastPrompt string    `json:"last_prompt,omitempty"`
	Resume     string    `json:"resume"`
	Seen       time.Time `json:"seen"`  // the last look that found it open
	Found      time.Time `json:"found"` // the first look without it
	Told       bool      `json:"told"`  // counted for a notification already
}

// lostRules bound what is remembered: lost.keep and lost.days.
type lostRules struct {
	keep int
	age  time.Duration
}

func (c Config) lostRules() lostRules {
	return lostRules{c.Lost.Keep, time.Duration(c.Lost.Days) * 24 * time.Hour}
}

// worthKeeping: a person's conversation with something in it and a command
// that takes it up. Scratch directories are test runs.
func (p past) worthKeeping() bool {
	return p.Live && p.Saved && !p.Program && p.Resume != "" && !scratch(p.Dir)
}

// lose answers the conversations to offer again after a look at now.
func lose(old memory, now []Session, at time.Time, rules lostRules) []gone {
	open := map[string]bool{}
	windows := map[string]string{} // host and pid -> when its program started
	cut := map[string]bool{}
	for _, s := range now {
		if s.Live {
			open[s.ID] = true
			windows[s.Host+" "+strconv.Itoa(s.PID)] = s.StartedAt
		} else if s.cut {
			cut[s.ID] = true
		}
	}
	there := map[string]bool{}
	for _, s := range now {
		there[s.ID] = true
	}
	out := []gone{}
	for id, was := range old.Sessions {
		if open[id] || !was.worthKeeping() || (there[id] && !cut[id]) {
			continue
		}
		// The same window went on to another conversation: a person moved on.
		if start, same := windows[was.Host+" "+strconv.Itoa(was.PID)]; same && start == was.StartedAt {
			continue
		}
		out = append(out, gone{ID: id, Title: was.Title, Project: was.Project, Dir: was.Dir, Host: was.Host,
			LastPrompt: was.LastPrompt, Resume: was.Resume, Seen: old.At, Found: at})
	}
	for _, g := range old.Lost {
		if !open[g.ID] && !slices.ContainsFunc(out, func(o gone) bool { return o.ID == g.ID }) {
			out = append(out, g)
		}
	}
	out = slices.DeleteFunc(out, func(g gone) bool { return at.Sub(g.Seen) > rules.age })
	slices.SortFunc(out, func(a, b gone) int { return cmp.Or(b.Seen.Compare(a.Seen), cmp.Compare(a.ID, b.ID)) })
	return out[:min(len(out), rules.keep)]
}

// tell answers how many conversations went away together and marks them told.
// It waits for one look after the last of them, so windows that close one
// after another within seconds count together, and a file caught half written
// is back before anybody hears of it. A single one is no news.
func tell(lost []gone, at time.Time) int {
	n := 0
	for _, g := range lost {
		if g.Told {
			continue
		}
		if !g.Found.Before(at) {
			return 0
		}
		n++
	}
	for i := range lost {
		lost[i].Told = true
	}
	if n < 2 {
		return 0
	}
	return n
}

// away reports that a source cannot be read now.
func (r *reading) away(path string) bool {
	return !slices.ContainsFunc(r.src, func(s source) bool { return s.path == path })
}

// ---- the watcher's memory on the disk ------------------------------------------

const (
	memoryFile = "watch.json"
	memoryOld  = "watch.previous.json"
	hiddenFile = "hidden.json"
)

// loadMemory reads the newest whole copy: a computer that stops in the middle
// of a write leaves the previous one.
func loadMemory() memory {
	for _, name := range []string{memoryFile, memoryOld} {
		var m memory
		if readJSON(dataFile(name), &m) && m.Sessions != nil {
			return m
		}
	}
	return memory{}
}

func saveMemory(m memory) error {
	name := dataFile(memoryFile)
	return replaceJSON(name, m, func() error {
		var whole memory
		if !readJSON(name, &whole) || whole.Sessions == nil {
			return nil // never put a broken file over the good copy
		}
		return os.Rename(name, dataFile(memoryOld))
	})
}

// hide takes conversations off the list of lost ones; no id means all of them.
func hide(id string, rules lostRules) (int, error) {
	if err := hasData(); err != nil {
		return 0, err
	}
	lock, err := os.OpenFile(filepath.Join(os.Getenv("KOMBINAT_DATA"), "hidden.lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return 0, err
	}
	defer lock.Close()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); err != nil {
		return 0, err
	}
	hidden := map[string]time.Time{}
	readJSON(dataFile(hiddenFile), &hidden)
	n := 0
	now := time.Now()
	for _, g := range visible(loadMemory().Lost, hidden) {
		if id == "" || g.ID == id {
			hidden[g.ID] = now
			n++
		}
	}
	if n == 0 && id != "" {
		return 0, fail("not_found", "this conversation is not on the list")
	}
	for k, at := range hidden {
		if now.Sub(at) > rules.age {
			delete(hidden, k)
		}
	}
	return n, replaceJSON(dataFile(hiddenFile), hidden, nil)
}

// visible leaves out what was hidden after it went away.
func visible(lost []gone, hidden map[string]time.Time) []gone {
	out := []gone{}
	for _, g := range lost {
		if at, ok := hidden[g.ID]; !ok || at.Before(g.Found) {
			out = append(out, g)
		}
	}
	return out
}

// lostNow is the list for people: what the watcher remembers, without what is
// hidden or open again.
func lostNow(now []Session, rules lostRules) []Session {
	hidden := map[string]time.Time{}
	readJSON(dataFile(hiddenFile), &hidden)
	out := []Session{}
	for _, g := range visible(loadMemory().Lost, hidden) {
		if len(out) == rules.keep || time.Since(g.Seen) > rules.age || slices.ContainsFunc(now, func(s Session) bool { return s.Live && s.ID == g.ID }) {
			continue
		}
		out = append(out, Session{ID: g.ID, Kind: "history", Status: "history", Title: g.Title, Project: g.Project, Dir: g.Dir, Host: g.Host,
			LastPrompt: g.LastPrompt, Resume: g.Resume, Since: g.Seen.UTC().Format(time.RFC3339)})
	}
	return out
}
