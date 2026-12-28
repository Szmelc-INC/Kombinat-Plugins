package wk

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
)

// valueRe is what a per-job model or effort may look like: the fleet
// adapters' own rule, so a value never reads as a flag.
var valueRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:/@+-]{0,127}$`)

// fleetExitNotFound is the fleet's exit code for an agent it does not know.
const fleetExitNotFound = 3

// RunCLI runs another module's cli entrypoint with args. It returns the
// stdout and exit code of a run that ended; a run the core could not make
// or finish (no bus, a refusal, a timeout) is an error with exit code -1.
func (b *Bus) RunCLI(module string, args []string) (string, int, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	var res struct {
		Status   string `json:"status"`
		ExitCode int    `json:"exit_code"`
		Stdout   string `json:"stdout"`
		Stderr   string `json:"stderr"`
		Error    string `json:"error"`
	}
	if _, err := b.do(ctx, http.MethodPost, "/modules/"+module+"/run", map[string]any{"entrypoint": "cli", "args": args}, &res); err != nil {
		return "", -1, err
	}
	if res.Error != "" {
		return res.Stdout, -1, fmt.Errorf("%s: %s", module, res.Error)
	}
	if res.ExitCode != 0 {
		return res.Stdout, res.ExitCode, fmt.Errorf("%s: exit %d: %s", module, res.ExitCode, lastLine(res.Stderr))
	}
	return res.Stdout, 0, nil
}

// fleetAgent is the part of the fleet's `--json show NAME` the worker reads.
type fleetAgent struct {
	Name           string   `json:"name"`
	Source         string   `json:"source"`
	Driver         string   `json:"driver"`
	Access         string   `json:"access"`
	Command        []string `json:"command"`
	Adapter        string   `json:"adapter"`
	Tier           string   `json:"tier"`
	TimeoutSeconds int      `json:"timeout_seconds"`
	PassEnv        []string `json:"pass_env"`
	Models         []string `json:"models"`
	Efforts        []string `json:"efforts"`
	Found          bool     `json:"found"`
	Missing        string   `json:"missing"`
}

// fromFleet checks one registry answer by the worker's own rules: the
// registry is another module, so what it says is data.
func (w *Worker) fromFleet(name, raw string) (Agent, error) {
	var fa fleetAgent
	if err := json.Unmarshal([]byte(raw), &fa); err != nil {
		return Agent{}, fail(exitConfig, "the fleet's answer for %s is not an agent: %v", name, err)
	}
	if fa.Name != name {
		return Agent{}, fail(exitConfig, "asked the fleet for %s, it answered with %q", name, fa.Name)
	}
	if !fa.Found {
		return Agent{}, fail(exitConfig, "agent %s cannot run here: %s", name, cleanLine(fa.Missing, 300))
	}
	a := Agent{Name: fa.Name, Command: fa.Command, Adapter: fa.Adapter, Tier: fa.Tier, TimeoutSeconds: fa.TimeoutSeconds,
		PassEnv: fa.PassEnv, Source: "fleet", Driver: fa.Driver, Access: fa.Access, Models: fa.Models, Efforts: fa.Efforts}
	if fa.Source != "" {
		a.Source = "fleet:" + cleanLine(fa.Source, 80)
	}
	if err := checkAgent(&a, w.Cfg.Run.TimeoutSeconds); err != nil {
		return Agent{}, fail(exitConfig, "the fleet's agent is refused: %v", err)
	}
	switch {
	case a.Access != "read" && a.Access != "full":
		return Agent{}, fail(exitConfig, "the fleet's agent %s has access %q, not read or full", name, a.Access)
	case a.Access == "full" && a.Tier != "exec":
		return Agent{}, fail(exitConfig, "the fleet's agent %s has full access below tier exec", name)
	case a.Driver == "" && (len(a.Models) > 0 || len(a.Efforts) > 0):
		return Agent{}, fail(exitConfig, "the fleet's agent %s lists per-job values without a driver", name)
	}
	for _, v := range append(slices.Clone(a.Models), a.Efforts...) {
		if !valueRe.MatchString(v) {
			return Agent{}, fail(exitConfig, "the fleet's agent %s allows the value %q", name, v)
		}
	}
	return a, nil
}

// LookupAgent finds the agent a job will run: the fleet's answer when the
// fleet answers (found or not, it is final), else the worker's own list.
// note says why the own list was used.
func (w *Worker) LookupAgent(name string) (a Agent, note string, err error) {
	if !nameRe.MatchString(name) {
		return Agent{}, "", fail(exitUsage, "%q is not an agent name", name)
	}
	switch {
	case w.Cfg.Fleet.Module == "":
		note = "fleet.module is off"
	case !w.Bus.Has():
		note = "no module bus"
	default:
		out, code, rerr := w.Bus.RunCLI(w.Cfg.Fleet.Module, []string{"--json", "show", name})
		switch {
		case rerr == nil:
			a, err := w.fromFleet(name, out)
			return a, "", err
		case code == fleetExitNotFound:
			return Agent{}, "", fail(exitNotFound, "no agent %q in the %s registry", name, w.Cfg.Fleet.Module)
		}
		note = "the " + w.Cfg.Fleet.Module + " module did not answer (" + cleanLine(rerr.Error(), 200) + ")"
	}
	a, ok := w.Cfg.Agent(name)
	if !ok {
		return Agent{}, note, fail(exitNotFound, "no agent %q in the worker's own agents list (%s)", name, note)
	}
	return a, note, nil
}

// withParams puts a job's model and effort into an agent's argv: the value
// after an existing --model or --effort is replaced, else the pair is added,
// so the stamped command holds each flag once.
func withParams(cmd []string, model, effort string) []string {
	out := slices.Clone(cmd)
	for _, p := range [][2]string{{"--model", model}, {"--effort", effort}} {
		if p[1] == "" {
			continue
		}
		i := slices.Index(out[1:], p[0])
		if i >= 0 && i+2 < len(out) {
			out[i+2] = p[1]
			continue
		}
		out = append(out, p[0], p[1])
	}
	return out
}

// checkParams refuses a model or effort the agent does not allow.
func checkParams(a Agent, model, effort string) error {
	for _, p := range []struct {
		flag, v string
		list    []string
	}{{"--model", model, a.Models}, {"--effort", effort, a.Efforts}} {
		if p.v == "" {
			continue
		}
		if !valueRe.MatchString(p.v) {
			return fail(exitUsage, "%s %q: letters, digits and ._:/@+- only, not starting with -", p.flag, p.v)
		}
		if a.Driver == "" {
			return fail(exitUsage, "%s: agent %s is not a fleet driver agent, so it takes no per-job values", p.flag, a.Name)
		}
		if !slices.Contains(p.list, p.v) {
			allowed := strings.Join(p.list, ", ")
			if allowed == "" {
				allowed = "none"
			}
			return fail(exitUsage, "%s %q is not allowed for agent %s (allowed: %s)", p.flag, p.v, a.Name, allowed)
		}
	}
	return nil
}

// Human reports whether the caller may choose a directory: a run by hand,
// or an actor of workdir.actors.
func (w *Worker) Human() bool {
	return w.RawActor == "" || slices.Contains(w.Cfg.Workdir.Actors, w.RawActor)
}

// within reports whether p is root or lies under it (both clean, absolute).
func within(p, root string) bool {
	rel, err := filepath.Rel(root, p)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, "../")
}

func realPath(p string) string {
	if r, err := filepath.EvalSymlinks(p); err == nil {
		return r
	}
	return filepath.Clean(p)
}

// guarded are the directories a job may run neither in nor above: the
// worker's data and the Kombinat root, which holds secrets/.
func (w *Worker) guarded() []string {
	var g []string
	if r := os.Getenv("KOMBINAT_ROOT"); filepath.IsAbs(r) {
		g = append(g, realPath(r))
	}
	if w.Store.Dir != "" {
		d, _ := filepath.Abs(w.Store.Dir)
		g = append(g, realPath(d))
		// KOMBINAT_DATA is ROOT/var/modules/NAME.
		if mods := filepath.Dir(d); filepath.Base(mods) == "modules" && filepath.Base(filepath.Dir(mods)) == "var" {
			g = append(g, realPath(filepath.Dir(filepath.Dir(mods))))
		}
	}
	return g
}

// CheckDir resolves a directory a job asks to run in and checks it against
// workdir.roots and the guarded directories. It returns the resolved path.
func (w *Worker) CheckDir(p string) (string, error) {
	if len(w.Cfg.Workdir.Roots) == 0 {
		return "", fail(exitConfig, "workdir.roots is empty, so no job runs in a directory of its own (config/worker.local.toml)")
	}
	if !filepath.IsAbs(p) || strings.ContainsRune(p, 0) {
		return "", fail(exitUsage, "--dir %q must be an absolute path", p)
	}
	real, err := filepath.EvalSymlinks(p)
	if err != nil {
		return "", fail(exitUsage, "--dir: %v", err)
	}
	if st, err := os.Stat(real); err != nil || !st.IsDir() {
		return "", fail(exitUsage, "--dir %s is not a directory", p)
	}
	in := false
	for _, r := range w.Cfg.Workdir.Roots {
		if rr, err := filepath.EvalSymlinks(r); err == nil && within(real, rr) {
			in = true
			break
		}
	}
	if !in {
		return "", fail(exitConfig, "--dir %s is not inside workdir.roots (%s)", real, strings.Join(w.Cfg.Workdir.Roots, ", "))
	}
	for _, g := range w.guarded() {
		if within(real, g) || within(g, real) {
			return "", fail(exitConfig, "--dir %s holds or lies inside %s, which an agent never works in", real, g)
		}
	}
	return real, nil
}
