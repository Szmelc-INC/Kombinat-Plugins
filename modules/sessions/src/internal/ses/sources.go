package ses

import (
	"bytes"
	"context"
	"encoding/csv"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// source is one configuration directory of the agent.
type source struct {
	path    string
	windows bool // written by programs of the Windows side of WSL
}

const (
	cmdExe      = "/mnt/c/Windows/System32/cmd.exe"
	tasklistExe = "/mnt/c/Windows/System32/tasklist.exe"
	pidsFresh   = 4 * time.Second
)

func dataFile(name string) string {
	dir := os.Getenv("KOMBINAT_DATA")
	if dir == "" {
		return ""
	}
	return filepath.Join(dir, name)
}

func readJSON(path string, v any) bool {
	raw, err := os.ReadFile(path)
	return err == nil && json.Unmarshal(raw, v) == nil
}

// writeJSON replaces a file of the module's own data directory in one step.
func writeJSON(path string, v any) error { return putJSON(path, v, false, nil) }

// replaceJSON is writeJSON for what cannot be read anew: the bytes are on the
// disk before the file takes its name. before runs between the two.
func replaceJSON(path string, v any, before func() error) error {
	return putJSON(path, v, true, before)
}

func putJSON(path string, v any, sync bool, before func() error) error {
	if path == "" {
		return nil
	}
	raw, err := json.Marshal(v)
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".tmp-*")
	if err != nil {
		return err
	}
	_, err = f.Write(raw)
	if err == nil && sync {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil && before != nil {
		err = before()
	}
	if err == nil {
		err = os.Rename(f.Name(), path)
	}
	if err != nil {
		os.Remove(f.Name())
	} else if sync {
		if d, derr := os.Open(filepath.Dir(path)); derr == nil {
			_ = d.Sync()
			d.Close()
		}
	}
	return err
}

func program(path string, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, path, args...)
	cmd.Dir = "/mnt/c"
	return cmd.Output()
}

var drivePath = regexp.MustCompile(`^([A-Za-z]):[\\/](.*)$`)

// localPath is a path as this system sees it: C:\x under WSL is /mnt/c/x.
func localPath(p string) string {
	if m := drivePath.FindStringSubmatch(p); m != nil {
		return "/mnt/" + strings.ToLower(m[1]) + "/" + strings.ReplaceAll(m[2], `\`, "/")
	}
	if filepath.IsAbs(p) {
		return p
	}
	return ""
}

// windowsHome is the profile of the Windows user under WSL, or "". Only that
// profile is read: nobody sees another person's sessions.
func windowsHome() string {
	if _, err := os.Stat(cmdExe); err != nil {
		return ""
	}
	cache := dataFile("windows-home.json")
	var home string
	if readJSON(cache, &home) && isDir(home) {
		return home
	}
	out, err := program(cmdExe, "/d", "/c", "echo %USERPROFILE%")
	if err != nil {
		return ""
	}
	home = localPath(strings.TrimSpace(string(out)))
	if home == "" || !isDir(home) {
		return ""
	}
	_ = writeJSON(cache, home)
	return home
}

func isDir(p string) bool {
	st, err := os.Stat(p)
	return err == nil && st.IsDir()
}

func sources(c Config) []source {
	dirs := slices.Clone(c.Sources.Dirs)
	if len(dirs) == 0 {
		if home, err := os.UserHomeDir(); err == nil {
			dirs = append(dirs, filepath.Join(home, ".claude"))
		}
		if c.Sources.Windows {
			if home := windowsHome(); home != "" {
				dirs = append(dirs, filepath.Join(home, ".claude"))
			}
		}
	}
	var out []source
	for _, d := range dirs {
		if isDir(filepath.Join(d, "sessions")) || isDir(filepath.Join(d, "projects")) {
			out = append(out, source{d, strings.HasPrefix(d, "/mnt/")})
		}
	}
	return out
}

// windowsPrograms maps the running Windows processes to program names; ok is
// false when they cannot be listed.
func windowsPrograms() (map[int]string, bool) {
	cache := dataFile("windows-programs.json")
	pids := map[int]string{}
	if st, err := os.Stat(cache); err == nil && time.Since(st.ModTime()) < pidsFresh && readJSON(cache, &pids) {
		return pids, true
	}
	out, err := program(tasklistExe, "/FO", "CSV", "/NH")
	if err != nil {
		return nil, false
	}
	r := csv.NewReader(bytes.NewReader(out))
	r.FieldsPerRecord = -1
	r.LazyQuotes = true
	for {
		row, err := r.Read()
		if err != nil {
			break
		}
		if len(row) > 1 {
			if pid, err := strconv.Atoi(row[1]); err == nil {
				pids[pid] = strings.ToLower(row[0])
			}
		}
	}
	if len(pids) == 0 {
		return nil, false // no list at all is no proof that everything ended
	}
	_ = writeJSON(cache, pids)
	return pids, true
}

// alive tells a running session from the file a crashed one left behind. The
// program's name guards against a pid the system has given to something else.
type alive struct {
	asked bool
	known bool
	pids  map[int]string
}

func (a *alive) check(pid int, windows bool) bool {
	if pid <= 1 {
		return false
	}
	if !windows {
		raw, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/cmdline")
		return err == nil && bytes.Contains(bytes.ToLower(raw), []byte("claude"))
	}
	if !a.asked {
		a.pids, a.known = windowsPrograms()
		a.asked = true
	}
	return !a.known || slices.Contains([]string{"claude.exe", "node.exe", "bun.exe"}, a.pids[pid])
}
