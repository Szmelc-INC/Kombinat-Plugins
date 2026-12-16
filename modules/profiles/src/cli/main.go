// Profiles: named bundles of enabled modules with a display name, switched
// and switched back in one call, exported and imported as JSON. Lifecycle
// calls go through the module bus (modules.lifecycle, DECISIONS.md 39); the
// data lives in KOMBINAT_DATA. Profiles never hold or touch secrets.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
)

const (
	exitOK       = 0
	exitUsage    = 2
	exitNotFound = 3
	exitConflict = 4
	exitConfig   = 5
	exitBus      = 6
	dataFile     = "profiles.json"
	exportFormat = 1
)

var nameRe = regexp.MustCompile(`^[a-z][a-z0-9]*(-[a-z0-9]+)*$`)

// alwaysProtected can never be switched by a profile, whatever the config says.
var alwaysProtected = []string{"profiles"}

type profile struct {
	DisplayName string          `json:"display_name"`
	Modules     map[string]bool `json:"modules"`
}

type store struct {
	Profiles map[string]profile `json:"profiles"`
	Active   string             `json:"active"`
	// Previous is what the last switch changed, as it was before: back restores it.
	Previous *snapshot `json:"previous,omitempty"`
}

type snapshot struct {
	Active  string          `json:"active"`
	Modules map[string]bool `json:"modules"`
}

type config struct {
	Profiles struct {
		Protected   []string `json:"protected"`
		Max         int      `json:"max"`
		DisplayName string   `json:"display_name"`
	} `json:"profiles"`
}

type failure struct {
	code int
	msg  string
}

func (f failure) Error() string { return f.msg }

func fail(code int, format string, a ...any) error { return failure{code, fmt.Sprintf(format, a...)} }

type env struct {
	cfg    config
	data   string
	events string
	out    io.Writer
	json   bool
	stdin  io.Reader
}

func main() { os.Exit(run(os.Args[1:], os.Stdin, os.Stdout, os.Stderr)) }

func run(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	e := &env{out: stdout, stdin: stdin}
	if len(args) > 0 && args[0] == "--json" {
		e.json, args = true, args[1:]
	}
	if len(args) == 0 || args[0] == "help" || args[0] == "--help" || args[0] == "-h" {
		fmt.Fprint(stdout, help)
		return exitOK
	}
	err := e.setup()
	if err == nil {
		err = e.dispatch(args[0], args[1:])
	}
	if err == nil {
		return exitOK
	}
	fmt.Fprintln(stderr, "profiles:", err)
	var f failure
	if errors.As(err, &f) {
		return f.code
	}
	return exitBus
}

const help = `profiles — named bundles of enabled modules, switched and switched back in one call

  list                                   every profile; * marks the active one
  show NAME                              one profile
  save NAME [--display-name TEXT]        store which modules are on now (protected ones left out)
  set NAME [MODULE=on|off ...] [--display-name TEXT] [--drop MODULE]   create or edit a profile
  switch NAME                            turn its modules on and off; remembers what it changed
  back                                   undo the last switch (or back)
  delete NAME                            remove a profile (not the active one)
  export NAME                            print the profile as JSON
  import [--force] < FILE                store a profile from JSON on stdin (through kombinat: module run --stdin profiles -- import)
  whoami                                 the human's display name (active profile, else config)
  config                                 the merged config as JSON

  --json before the command prints JSON. Protected modules (profiles.protected, and
  profiles itself) are never switched. Switching needs the modules.lifecycle grant.
`

func (e *env) setup() error {
	c := &e.cfg
	c.Profiles.Protected = []string{"profiles", "control", "interfaces-web", "interfaces-tui", "workshop"}
	c.Profiles.Max = 50
	if raw := os.Getenv("KOMBINAT_CONFIG"); raw != "" {
		if err := json.Unmarshal([]byte(raw), c); err != nil {
			return fail(exitConfig, "KOMBINAT_CONFIG: %v", err)
		}
	}
	for _, p := range c.Profiles.Protected {
		if !nameRe.MatchString(p) {
			return fail(exitConfig, "profiles.protected: %q is not a module name", p)
		}
	}
	if c.Profiles.Max < 1 || c.Profiles.Max > 500 {
		return fail(exitConfig, "profiles.max must be 1-500")
	}
	if len(c.Profiles.DisplayName) > 80 || strings.ContainsAny(c.Profiles.DisplayName, "\x00\n\r") {
		return fail(exitConfig, "profiles.display_name must be one line of at most 80 bytes")
	}
	e.data = os.Getenv("KOMBINAT_DATA")
	e.events = os.Getenv("KOMBINAT_EVENTS")
	return nil
}

func (e *env) dispatch(cmd string, args []string) error {
	switch cmd {
	case "config":
		return e.print(e.cfg, func() {
			b, _ := json.Marshal(map[string]any{"profiles": e.cfg.Profiles})
			fmt.Fprintln(e.out, string(b))
		})
	case "list":
		return e.list(args)
	case "show":
		return e.show(args)
	case "save":
		return e.save(args)
	case "set":
		return e.set(args)
	case "switch":
		return e.switchTo(args)
	case "back":
		return e.back(args)
	case "delete":
		return e.delete(args)
	case "export":
		return e.export(args)
	case "import":
		return e.importProfile(args)
	case "whoami":
		return e.whoami(args)
	}
	return fail(exitUsage, "unknown command %q (see help)", cmd)
}

// ---- storage ----------------------------------------------------------------

func (e *env) load() (*store, error) {
	if e.data == "" || !filepath.IsAbs(e.data) {
		return nil, fail(exitConfig, "KOMBINAT_DATA must name the module's data directory: run through kombinat")
	}
	s := &store{Profiles: map[string]profile{}}
	b, err := os.ReadFile(filepath.Join(e.data, dataFile))
	if errors.Is(err, os.ErrNotExist) {
		return s, nil
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(b, s); err != nil {
		return nil, fmt.Errorf("%s: %v", dataFile, err)
	}
	if s.Profiles == nil {
		s.Profiles = map[string]profile{}
	}
	return s, nil
}

// write replaces the data file in one rename.
func (e *env) write(s *store) error {
	b, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(e.data, ".profiles-*.json")
	if err != nil {
		return err
	}
	if _, err := tmp.Write(append(b, '\n')); err != nil {
		tmp.Close()
		os.Remove(tmp.Name())
		return err
	}
	if err := tmp.Close(); err != nil {
		os.Remove(tmp.Name())
		return err
	}
	return os.Rename(tmp.Name(), filepath.Join(e.data, dataFile))
}

// emit appends one event for the core to log (KOMBINAT_EVENTS); by hand it logs nothing.
func (e *env) emit(action, subject, summary string, payload map[string]any) {
	if e.events == "" {
		return
	}
	b, _ := json.Marshal(map[string]any{"action": "profiles." + action, "subject": subject, "summary": summary, "payload": payload})
	f, err := os.OpenFile(e.events, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		return
	}
	defer f.Close()
	_, _ = f.Write(append(b, '\n'))
}

func (e *env) print(v any, text func()) error {
	if e.json {
		enc := json.NewEncoder(e.out)
		enc.SetIndent("", "  ")
		return enc.Encode(v)
	}
	text()
	return nil
}

// ---- validation ---------------------------------------------------------------

func (e *env) protected(m string) bool {
	for _, p := range append(append([]string{}, alwaysProtected...), e.cfg.Profiles.Protected...) {
		if p == m {
			return true
		}
	}
	return false
}

func needName(what, n string) error {
	if !nameRe.MatchString(n) || len(n) > 40 {
		return fail(exitUsage, "%s %q must be kebab-case, at most 40 characters", what, n)
	}
	return nil
}

func cleanDisplay(s string) (string, error) {
	s = strings.TrimSpace(s)
	if len(s) > 80 || strings.ContainsFunc(s, func(r rune) bool {
		return r < 0x20 || r == 0x7f || (r >= 0x202a && r <= 0x202e) || (r >= 0x2066 && r <= 0x2069)
	}) {
		return "", fail(exitUsage, "the display name must be one plain line of at most 80 bytes")
	}
	return s, nil
}

// check validates a profile against the rules every stored profile keeps.
func (e *env) check(p profile) error {
	if _, err := cleanDisplay(p.DisplayName); err != nil {
		return err
	}
	if len(p.Modules) > 500 {
		return fail(exitUsage, "a profile lists at most 500 modules")
	}
	for m := range p.Modules {
		if err := needName("module", m); err != nil {
			return err
		}
		if e.protected(m) {
			return fail(exitUsage, "%s is protected (profiles.protected): no profile switches it", m)
		}
	}
	return nil
}

// ---- commands -----------------------------------------------------------------

func (e *env) list(args []string) error {
	if len(args) > 0 {
		return fail(exitUsage, "list takes no arguments")
	}
	s, err := e.load()
	if err != nil {
		return err
	}
	names := sortedKeys(s.Profiles)
	type row struct {
		Name        string `json:"name"`
		DisplayName string `json:"display_name"`
		Modules     int    `json:"modules"`
		Active      bool   `json:"active"`
	}
	rows := []row{}
	for _, n := range names {
		rows = append(rows, row{n, s.Profiles[n].DisplayName, len(s.Profiles[n].Modules), n == s.Active})
	}
	return e.print(map[string]any{"profiles": rows, "active": s.Active, "can_go_back": s.Previous != nil}, func() {
		if len(rows) == 0 {
			fmt.Fprintln(e.out, "no profiles yet: save NAME stores the modules that are on now")
			return
		}
		for _, r := range rows {
			mark := " "
			if r.Active {
				mark = "*"
			}
			fmt.Fprintf(e.out, "%s %-20s %3d modules  %s\n", mark, r.Name, r.Modules, r.DisplayName)
		}
	})
}

func (e *env) show(args []string) error {
	if len(args) != 1 {
		return fail(exitUsage, "show takes one profile name")
	}
	s, err := e.load()
	if err != nil {
		return err
	}
	p, ok := s.Profiles[args[0]]
	if !ok {
		return fail(exitNotFound, "no profile %q", args[0])
	}
	return e.print(map[string]any{"name": args[0], "display_name": p.DisplayName, "modules": p.Modules, "active": s.Active == args[0]}, func() {
		fmt.Fprintf(e.out, "%s  %s\n", args[0], p.DisplayName)
		for _, m := range sortedKeys(p.Modules) {
			fmt.Fprintf(e.out, "  %-24s %s\n", m, onOff(p.Modules[m]))
		}
	})
}

func (e *env) save(args []string) error {
	name, display, rest, err := nameAndDisplay("save", args)
	if err != nil {
		return err
	}
	if len(rest) > 0 {
		return fail(exitUsage, "save takes NAME and --display-name only")
	}
	s, err := e.load()
	if err != nil {
		return err
	}
	mods, err := e.modules()
	if err != nil {
		return err
	}
	p := profile{DisplayName: display, Modules: map[string]bool{}}
	if old, ok := s.Profiles[name]; ok && display == "" {
		p.DisplayName = old.DisplayName
	}
	for _, m := range mods {
		if m.Status == "invalid" || e.protected(m.Name) {
			continue
		}
		p.Modules[m.Name] = m.Status != "disabled"
	}
	if err := e.store(s, name, p); err != nil {
		return err
	}
	e.emit("saved", name, fmt.Sprintf("saved profile %s (%d modules)", name, len(p.Modules)), map[string]any{"modules": len(p.Modules)})
	return e.print(map[string]any{"name": name, "modules": p.Modules}, func() {
		fmt.Fprintf(e.out, "saved %s: %d modules\n", name, len(p.Modules))
	})
}

func (e *env) set(args []string) error {
	name, display, rest, err := nameAndDisplay("set", args)
	if err != nil {
		return err
	}
	s, err := e.load()
	if err != nil {
		return err
	}
	p := s.Profiles[name]
	if p.Modules == nil {
		p.Modules = map[string]bool{}
	}
	if display != "" {
		p.DisplayName = display
	}
	for i := 0; i < len(rest); i++ {
		a := rest[i]
		if a == "--drop" {
			if i+1 >= len(rest) {
				return fail(exitUsage, "--drop needs a module name")
			}
			delete(p.Modules, rest[i+1])
			i++
			continue
		}
		m, state, ok := strings.Cut(a, "=")
		if !ok || (state != "on" && state != "off") {
			return fail(exitUsage, "%q: want MODULE=on or MODULE=off", a)
		}
		p.Modules[m] = state == "on"
	}
	if err := e.store(s, name, p); err != nil {
		return err
	}
	e.emit("saved", name, fmt.Sprintf("edited profile %s (%d modules)", name, len(p.Modules)), map[string]any{"modules": len(p.Modules)})
	return e.print(map[string]any{"name": name, "display_name": p.DisplayName, "modules": p.Modules}, func() {
		fmt.Fprintf(e.out, "stored %s: %d modules\n", name, len(p.Modules))
	})
}

func (e *env) store(s *store, name string, p profile) error {
	if err := e.check(p); err != nil {
		return err
	}
	if _, exists := s.Profiles[name]; !exists && len(s.Profiles) >= e.cfg.Profiles.Max {
		return fail(exitConflict, "already %d profiles (profiles.max)", e.cfg.Profiles.Max)
	}
	s.Profiles[name] = p
	return e.write(s)
}

func (e *env) switchTo(args []string) error {
	if len(args) != 1 {
		return fail(exitUsage, "switch takes one profile name")
	}
	s, err := e.load()
	if err != nil {
		return err
	}
	p, ok := s.Profiles[args[0]]
	if !ok {
		return fail(exitNotFound, "no profile %q", args[0])
	}
	if err := e.check(p); err != nil {
		return err
	}
	return e.apply(s, args[0], p.Modules, "switched", "switched to "+args[0])
}

func (e *env) back(args []string) error {
	if len(args) > 0 {
		return fail(exitUsage, "back takes no arguments")
	}
	s, err := e.load()
	if err != nil {
		return err
	}
	if s.Previous == nil {
		return fail(exitNotFound, "nothing to go back to: no switch yet")
	}
	prev := *s.Previous
	return e.apply(s, prev.Active, prev.Modules, "back", "went back")
}

// apply turns modules on and off, remembers what it changed for back, and
// reports every module it could not change; a partial switch still records.
func (e *env) apply(s *store, active string, want map[string]bool, action, summary string) error {
	mods, err := e.modules()
	if err != nil {
		return err
	}
	status := map[string]string{}
	for _, m := range mods {
		status[m.Name] = m.Status
	}
	before := snapshot{Active: s.Active, Modules: map[string]bool{}}
	var changed, skipped, failed []string
	for _, m := range sortedKeys(want) {
		if e.protected(m) {
			skipped = append(skipped, m+" (protected)")
			continue
		}
		st, known := status[m]
		switch {
		case !known:
			skipped = append(skipped, m+" (not installed)")
			continue
		case st == "invalid":
			skipped = append(skipped, m+" (invalid)")
			continue
		}
		on := st != "disabled"
		var verb string
		switch {
		case want[m] && st == "disabled":
			verb = "enable"
		case want[m] && st == "stopped":
			verb = "start"
		case !want[m] && on:
			verb = "disable"
		default:
			continue
		}
		if err := e.lifecycle(m, verb); err != nil {
			failed = append(failed, m+": "+err.Error())
			continue
		}
		before.Modules[m] = on
		changed = append(changed, m)
	}
	s.Previous, s.Active = &before, active
	if err := e.write(s); err != nil {
		return err
	}
	e.emit(action, orDash(active), fmt.Sprintf("%s: %d changed, %d failed", summary, len(changed), len(failed)),
		map[string]any{"profile": active, "changed": changed, "skipped": skipped, "failed": failed})
	err = e.print(map[string]any{"active": active, "changed": nonNil(changed), "skipped": nonNil(skipped), "failed": nonNil(failed)}, func() {
		fmt.Fprintf(e.out, "%s: %d changed (%s)\n", summary, len(changed), strings.Join(changed, ", "))
		for _, x := range skipped {
			fmt.Fprintf(e.out, "  skipped %s\n", x)
		}
		for _, x := range failed {
			fmt.Fprintf(e.out, "  failed %s\n", x)
		}
	})
	if err == nil && len(failed) > 0 {
		return fail(exitBus, "%d module(s) could not be changed; back undoes the rest", len(failed))
	}
	return err
}

func (e *env) delete(args []string) error {
	if len(args) != 1 {
		return fail(exitUsage, "delete takes one profile name")
	}
	s, err := e.load()
	if err != nil {
		return err
	}
	if _, ok := s.Profiles[args[0]]; !ok {
		return fail(exitNotFound, "no profile %q", args[0])
	}
	if s.Active == args[0] {
		return fail(exitConflict, "%s is active: switch to another profile first", args[0])
	}
	delete(s.Profiles, args[0])
	if err := e.write(s); err != nil {
		return err
	}
	e.emit("deleted", args[0], "deleted profile "+args[0], nil)
	return e.print(map[string]any{"deleted": args[0]}, func() { fmt.Fprintf(e.out, "deleted %s\n", args[0]) })
}

type exported struct {
	Format      int             `json:"kombinat_profile"`
	Name        string          `json:"name"`
	DisplayName string          `json:"display_name"`
	Modules     map[string]bool `json:"modules"`
}

func (e *env) export(args []string) error {
	if len(args) != 1 {
		return fail(exitUsage, "export takes one profile name")
	}
	s, err := e.load()
	if err != nil {
		return err
	}
	p, ok := s.Profiles[args[0]]
	if !ok {
		return fail(exitNotFound, "no profile %q", args[0])
	}
	b, _ := json.MarshalIndent(exported{exportFormat, args[0], p.DisplayName, p.Modules}, "", "  ")
	fmt.Fprintln(e.out, string(b))
	return nil
}

func (e *env) importProfile(args []string) error {
	force := false
	for _, a := range args {
		if a != "--force" {
			return fail(exitUsage, "import takes only --force; the profile comes on stdin")
		}
		force = true
	}
	dec := json.NewDecoder(io.LimitReader(e.stdin, 1<<20))
	dec.DisallowUnknownFields()
	var x exported
	if err := dec.Decode(&x); err != nil {
		return fail(exitUsage, "stdin is not one profile document: %v", err)
	}
	if x.Format != exportFormat {
		return fail(exitUsage, "kombinat_profile must be %d", exportFormat)
	}
	if err := needName("profile", x.Name); err != nil {
		return err
	}
	if x.Modules == nil {
		x.Modules = map[string]bool{}
	}
	s, err := e.load()
	if err != nil {
		return err
	}
	if _, exists := s.Profiles[x.Name]; exists && !force {
		return fail(exitConflict, "profile %q exists; import --force replaces it", x.Name)
	}
	display, err := cleanDisplay(x.DisplayName)
	if err != nil {
		return err
	}
	if err := e.store(s, x.Name, profile{DisplayName: display, Modules: x.Modules}); err != nil {
		return err
	}
	e.emit("imported", x.Name, fmt.Sprintf("imported profile %s (%d modules)", x.Name, len(x.Modules)), map[string]any{"modules": len(x.Modules)})
	return e.print(map[string]any{"name": x.Name, "modules": x.Modules}, func() {
		fmt.Fprintf(e.out, "imported %s: %d modules\n", x.Name, len(x.Modules))
	})
}

func (e *env) whoami(args []string) error {
	if len(args) > 0 {
		return fail(exitUsage, "whoami takes no arguments")
	}
	s, err := e.load()
	if err != nil {
		return err
	}
	name := e.cfg.Profiles.DisplayName
	if p, ok := s.Profiles[s.Active]; ok && p.DisplayName != "" {
		name = p.DisplayName
	}
	return e.print(map[string]any{"display_name": name, "profile": s.Active}, func() { fmt.Fprintln(e.out, name) })
}

// ---- the module bus -------------------------------------------------------------

type moduleInfo struct {
	Name   string `json:"name"`
	Status string `json:"status"`
}

func (e *env) bus(method, path string, v any) error {
	sock := os.Getenv("KOMBINAT_BUS")
	if sock == "" {
		return fail(exitConfig, "no module bus: run through kombinat with the modules.lifecycle grant (config/core.toml: modules.grants = [\"profiles:modules.lifecycle\"])")
	}
	c := &http.Client{Timeout: 20 * time.Second, Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", sock)
	}}}
	req, err := http.NewRequest(method, "http://bus"+path, nil)
	if err != nil {
		return err
	}
	res, err := c.Do(req)
	if err != nil {
		return fmt.Errorf("module bus: %w", err)
	}
	defer res.Body.Close()
	var doc struct {
		OK    bool            `json:"ok"`
		Data  json.RawMessage `json:"data"`
		Error string          `json:"error"`
	}
	if err := json.NewDecoder(io.LimitReader(res.Body, 8<<20)).Decode(&doc); err != nil {
		return fmt.Errorf("module bus: bad answer: %w", err)
	}
	if !doc.OK {
		if res.StatusCode == http.StatusForbidden && method == http.MethodGet {
			return fail(exitConfig, "%s", doc.Error)
		}
		return errors.New(doc.Error)
	}
	if v != nil {
		return json.Unmarshal(doc.Data, v)
	}
	return nil
}

func (e *env) modules() ([]moduleInfo, error) {
	var mods []moduleInfo
	return mods, e.bus(http.MethodGet, "/modules", &mods)
}

func (e *env) lifecycle(name, verb string) error {
	return e.bus(http.MethodPost, "/modules/"+name+"/"+verb, nil)
}

// ---- helpers --------------------------------------------------------------------

func nameAndDisplay(cmd string, args []string) (name, display string, rest []string, err error) {
	if len(args) == 0 {
		return "", "", nil, fail(exitUsage, "%s needs a profile name", cmd)
	}
	name = args[0]
	if err := needName("profile", name); err != nil {
		return "", "", nil, err
	}
	for i := 1; i < len(args); i++ {
		if args[i] == "--display-name" {
			if i+1 >= len(args) {
				return "", "", nil, fail(exitUsage, "--display-name needs a value")
			}
			if display, err = cleanDisplay(args[i+1]); err != nil {
				return "", "", nil, err
			}
			i++
			continue
		}
		rest = append(rest, args[i])
	}
	return name, display, rest, nil
}

func sortedKeys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func onOff(b bool) string {
	if b {
		return "on"
	}
	return "off"
}

func orDash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

func nonNil(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}
