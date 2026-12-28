package fl

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"syscall"
)

// Agent is one registry entry as the worker and the interfaces see it: the
// worker's fields (name, command, adapter, tier, timeout_seconds, pass_env)
// plus what the fleet knows about it.
type Agent struct {
	Spec
	Command []string `json:"command"`
	Adapter string   `json:"adapter"`
	Source  string   `json:"source"`
	Found   bool     `json:"found"`
	Missing string   `json:"missing,omitempty"`
}

// driverProgram is the program each shipped adapter needs on PATH.
var driverProgram = map[string]string{"echo": "cat", "claude": "claude", "codex": "codex", "gemini": "gemini", "ollama": "ollama"}

// Fleet is one run of the module.
type Fleet struct {
	Cfg   Config
	Data  string
	Dir   string // the adapters directory
	Bus   *Bus
	Actor string
	// rawActor is KOMBINAT_ACTOR as given; "" is a run by hand (the human).
	rawActor string
	Logf     func(string, ...any)
}

func (f *Fleet) adaptersDir() string {
	if f.Cfg.Registry.AdaptersDir != "" {
		return f.Cfg.Registry.AdaptersDir
	}
	return f.Dir
}

// resolve composes the command an agent runs as and whether it can run here.
func (f *Fleet) resolve(s Spec, source string) Agent {
	a := Agent{Spec: s, Source: source, Adapter: s.Pool, Found: true}
	a.Spec.Command = nil
	if s.Driver == "" {
		a.Command = slices.Clone(s.Command)
		if _, err := exec.LookPath(s.Command[0]); err != nil {
			a.Found, a.Missing = false, fmt.Sprintf("%s is not on PATH", s.Command[0])
		}
		return a
	}
	script := filepath.Join(f.adaptersDir(), s.Driver+".sh")
	a.Command = []string{script, "--access", s.Access}
	if s.Model != "" {
		a.Command = append(a.Command, "--model", s.Model)
	}
	if s.Effort != "" {
		a.Command = append(a.Command, "--effort", s.Effort)
	}
	if st, err := os.Stat(script); err != nil || st.Mode()&0o111 == 0 {
		a.Found, a.Missing = false, fmt.Sprintf("adapter %s is missing or not executable", script)
	} else if _, err := exec.LookPath(driverProgram[s.Driver]); err != nil {
		a.Found, a.Missing = false, fmt.Sprintf("%s is not on PATH", driverProgram[s.Driver])
	}
	return a
}

// Registry is the merged agent list: config, then the agents of the modules
// in sources.modules, then discovered ones. An earlier source wins a name;
// names in registry.disabled are left out. Warnings say what was skipped.
func (f *Fleet) Registry() ([]Agent, []string, error) {
	var out []Agent
	var warns []string
	taken := map[string]string{}
	add := func(s Spec, source string) {
		if slices.Contains(f.Cfg.Registry.Disabled, s.Name) {
			return
		}
		if by, ok := taken[s.Name]; ok {
			warns = append(warns, fmt.Sprintf("%s from %s is shadowed by %s", s.Name, source, by))
			return
		}
		taken[s.Name] = source
		out = append(out, f.resolve(s, source))
	}
	for _, s := range f.Cfg.Agents {
		add(s, "config")
	}
	for _, m := range f.Cfg.Sources.Modules {
		specs, err := f.moduleAgents(m)
		if err != nil {
			warns = append(warns, fmt.Sprintf("module %s: %v", m, err))
			continue
		}
		for _, s := range specs {
			add(s, "module:"+m)
		}
	}
	disc, err := f.readDiscovered()
	if err != nil {
		return nil, nil, err
	}
	for _, s := range disc {
		add(s, "discovered")
	}
	return out, warns, nil
}

// moduleAgents asks a module for the agents it ships: its cli answers
// `--json fleet-agents` with a JSON array of specs. A module may not ship a
// full-access agent; such an entry, or an invalid one, is skipped whole.
func (f *Fleet) moduleAgents(m string) ([]Spec, error) {
	if !f.Bus.Has() {
		return nil, errors.New("no module bus (needs the modules.call grant)")
	}
	out, err := f.Bus.RunCLI(m, []string{"--json", "fleet-agents"})
	if err != nil {
		return nil, err
	}
	var specs []Spec
	if err := json.Unmarshal([]byte(out), &specs); err != nil {
		return nil, fmt.Errorf("fleet-agents is not a JSON array of agents: %v", err)
	}
	if len(specs) > 200 {
		return nil, fmt.Errorf("ships %d agents, more than 200", len(specs))
	}
	for i := range specs {
		if specs[i].Access == "full" {
			return nil, fmt.Errorf("%s: a module may not ship a full-access agent", specs[i].Name)
		}
		if err := specs[i].normalize(); err != nil {
			return nil, err
		}
	}
	return specs, nil
}

// Find returns one agent of the registry.
func (f *Fleet) Find(name string) (Agent, error) {
	all, _, err := f.Registry()
	if err != nil {
		return Agent{}, err
	}
	for _, a := range all {
		if a.Name == name {
			return a, nil
		}
	}
	return Agent{}, fail(exitNotFound, "no agent %q in the registry", name)
}

// ---- state files in KOMBINAT_DATA ---------------------------------------------------

func (f *Fleet) path(name string) (string, error) {
	if f.Data == "" {
		return "", fail(exitConfig, "KOMBINAT_DATA is not set: run through kombinat or set it")
	}
	return filepath.Join(f.Data, name), nil
}

// locked runs fn under an exclusive lock over the module's state files.
func (f *Fleet) locked(fn func() error) error {
	p, err := f.path(".lock")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(f.Data, 0o700); err != nil {
		return err
	}
	lf, err := os.OpenFile(p, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return err
	}
	defer lf.Close()
	if err := syscall.Flock(int(lf.Fd()), syscall.LOCK_EX); err != nil {
		return err
	}
	defer syscall.Flock(int(lf.Fd()), syscall.LOCK_UN) //nolint:errcheck
	return fn()
}

func (f *Fleet) readJSON(name string, v any) error {
	p, err := f.path(name)
	if err != nil {
		return err
	}
	raw, err := os.ReadFile(p)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if err := json.Unmarshal(raw, v); err != nil {
		return fmt.Errorf("%s: %v", p, err)
	}
	return nil
}

func (f *Fleet) writeJSON(name string, v any) error {
	p, err := f.path(name)
	if err != nil {
		return err
	}
	raw, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	tmp := p + ".tmp"
	if err := os.WriteFile(tmp, append(raw, '\n'), 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, p)
}

func (f *Fleet) readDiscovered() ([]Spec, error) {
	if f.Data == "" {
		return nil, nil
	}
	var specs []Spec
	if err := f.readJSON("discovered.json", &specs); err != nil {
		return nil, err
	}
	kept := specs[:0]
	for _, s := range specs {
		if s.normalize() == nil {
			kept = append(kept, s)
		}
	}
	sort.Slice(kept, func(i, j int) bool { return kept[i].Name < kept[j].Name })
	return kept, nil
}

func sanitizeName(s string) string {
	var b strings.Builder
	dash := false
	for _, r := range strings.ToLower(s) {
		ok := (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9')
		switch {
		case ok:
			b.WriteRune(r)
			dash = false
		case !dash && b.Len() > 0:
			b.WriteByte('-')
			dash = true
		}
	}
	return strings.Trim(b.String(), "-")
}
