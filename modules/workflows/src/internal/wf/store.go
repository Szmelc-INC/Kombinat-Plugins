package wf

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// Store is KOMBINAT_DATA: runs/ID.json, definitions/NAME.json and two locks.
type Store struct{ dir string }

func openStore() (Store, error) {
	dir := os.Getenv("KOMBINAT_DATA")
	if dir == "" {
		return Store{}, fail("config", "KOMBINAT_DATA must name the module's data directory: run through kombinat")
	}
	s := Store{dir}
	for _, d := range []string{"runs", "definitions"} {
		if err := os.MkdirAll(s.path(d), 0o700); err != nil {
			return s, err
		}
	}
	return s, nil
}

func (s Store) path(parts ...string) string {
	return filepath.Join(append([]string{s.dir}, parts...)...)
}

func (s Store) runFile(id int64) string { return s.path("runs", strconv.FormatInt(id, 10)+".json") }

// lock takes an exclusive lock; wait = false answers nil when another holds it.
func (s Store) lock(name string, wait bool) (func(), error) {
	f, err := os.OpenFile(s.path(name), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	how := syscall.LOCK_EX
	if !wait {
		how |= syscall.LOCK_NB
	}
	for {
		err = syscall.Flock(int(f.Fd()), how)
		if !errors.Is(err, syscall.EINTR) {
			break
		}
	}
	if errors.Is(err, syscall.EWOULDBLOCK) {
		f.Close()
		return nil, nil
	}
	if err != nil {
		f.Close()
		return nil, err
	}
	return func() { f.Close() }, nil
}

func writeFile(name string, v any) error {
	raw, err := json.Marshal(v)
	if err != nil {
		return err
	}
	tmp := name + ".new"
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	_, err = f.Write(raw)
	if err == nil {
		err = f.Sync() // a run must not forget a job it paid for
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	return os.Rename(tmp, name)
}

func (s Store) read(id int64) (*Run, error) {
	raw, err := os.ReadFile(s.runFile(id))
	if errors.Is(err, os.ErrNotExist) {
		return nil, fail("not_found", "no run %d", id)
	}
	if err != nil {
		return nil, err
	}
	var r Run
	if err := json.Unmarshal(raw, &r); err != nil {
		return nil, fail("internal", "run %d cannot be read: %v", id, err)
	}
	if r.Steps == nil {
		r.Steps = map[string]*StepState{}
	}
	return &r, nil
}

func (s Store) save(r *Run) error {
	r.Changed = now()
	return writeFile(s.runFile(r.ID), r)
}

func (s Store) ids() ([]int64, error) {
	list, err := os.ReadDir(s.path("runs"))
	if err != nil {
		return nil, err
	}
	var ids []int64
	for _, e := range list {
		if n, err := strconv.ParseInt(strings.TrimSuffix(e.Name(), ".json"), 10, 64); err == nil && strings.HasSuffix(e.Name(), ".json") {
			ids = append(ids, n)
		}
	}
	slices.Sort(ids)
	return ids, nil
}

// all reads every run, newest first; a file that cannot be read costs only itself.
func (s Store) all() ([]*Run, error) {
	ids, err := s.ids()
	if err != nil {
		return nil, err
	}
	runs := []*Run{}
	for i := len(ids) - 1; i >= 0; i-- {
		if r, err := s.read(ids[i]); err == nil {
			runs = append(runs, r)
		}
	}
	return runs, nil
}

// next gives a number no run ever had, also after runs were removed.
func (s Store) next() (int64, error) {
	raw, _ := os.ReadFile(s.path("last-id"))
	last, _ := strconv.ParseInt(strings.TrimSpace(string(raw)), 10, 64)
	ids, err := s.ids()
	if err != nil {
		return 0, err
	}
	if len(ids) > 0 {
		last = max(last, ids[len(ids)-1])
	}
	return last + 1, os.WriteFile(s.path("last-id"), []byte(strconv.FormatInt(last+1, 10)), 0o600)
}

// prune drops the oldest finished runs over the limit.
func (s Store) prune(keep int) {
	runs, err := s.all()
	if err != nil {
		return
	}
	ended := 0
	for _, r := range runs {
		if r.ended() && len(r.Cancels) == 0 && r.Unstamp == 0 && !r.Stamp.live() {
			if ended++; ended > keep {
				_ = os.Remove(s.runFile(r.ID))
				_ = os.RemoveAll(s.path("papers", strconv.FormatInt(r.ID, 10)))
			}
		}
	}
}

// change runs fn on one run under the lock and saves it.
func (s Store) change(id int64, fn func(*Run) error) (*Run, error) {
	unlock, err := s.lock("lock", true)
	if err != nil {
		return nil, err
	}
	defer unlock()
	r, err := s.read(id)
	if err != nil {
		return nil, err
	}
	if err := fn(r); err != nil {
		return nil, err
	}
	return r, s.save(r)
}

// The engine touches this file every turn; the page says when nobody does.
func (s Store) alive() bool {
	info, err := os.Stat(s.path("engine.alive"))
	return err == nil && time.Since(info.ModTime()) < 90*time.Second
}

func (s Store) beat() {
	t := time.Now()
	if os.Chtimes(s.path("engine.alive"), t, t) != nil {
		_ = os.WriteFile(s.path("engine.alive"), nil, 0o600)
	}
}

func token(run int64) string {
	b := make([]byte, 5)
	_, _ = rand.Read(b)
	return "wf" + strconv.FormatInt(run, 10) + "-" + hex.EncodeToString(b)
}
