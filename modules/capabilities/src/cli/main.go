// The cli entrypoint of the capabilities module: what each agent of the fleet
// can do, where that is known from, and the question "may AGENT do CAPABILITY".
// It keeps nothing: every answer is read from the fleet and the worker anew.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"text/tabwriter"
	"time"
)

const help = `capabilities — what each agent can do, and where that is known from

  table [AGENT]            every agent and capability; with AGENT each line with its reason
  may AGENT CAPABILITY     one question: exit 0 = yes, 7 = no; anything else = no answer, so not a yes
  config                   the merged config as JSON

  CAPABILITY: run, files.read, files.write, commands, network, conversation, private,
  tools:SET, model:VALUE, effort:VALUE, or a name registered in register.allow.
  States: declared, verified (a probe agrees), contradicted, unknown. Only a registered yes
  that nothing contradicts is a yes. --json before the command prints JSON.
  Exit codes: 0 ok, 1 internal, 2 usage, 3 not found, 5 config, 7 refused.
`

func main() { os.Exit(run(os.Args[1:], os.Stdout, os.Stderr)) }

func run(args []string, stdout, stderr io.Writer) int {
	asJSON := len(args) > 0 && args[0] == "--json"
	if asJSON {
		args = args[1:]
	}
	if len(args) == 0 || args[0] == "help" || args[0] == "--help" || args[0] == "-h" {
		fmt.Fprint(stdout, help)
		return 0
	}
	// The core stops a run after 30 s; an answer of its own is better than that.
	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
	defer cancel()
	cfg, err := loadConfig()
	if err == nil {
		s := &sources{cfg: cfg, now: time.Now()}
		switch {
		case args[0] == "table" && len(args) <= 2:
			err = s.table(ctx, args[1:], asJSON, stdout, stderr)
		case args[0] == "may" && len(args) == 3:
			err = s.may(ctx, args[1], args[2], asJSON, stdout, stderr)
		case args[0] == "config" && len(args) == 1:
			err = printJSON(stdout, cfg)
		default:
			err = fail(exitUsage, "unknown command or wrong number of arguments (see help)")
		}
	}
	if err == nil {
		return 0
	}
	fmt.Fprintln(stderr, "capabilities:", err)
	return exitCode(err)
}

func printJSON(w io.Writer, v any) error {
	b, err := json.MarshalIndent(v, "", "  ")
	if err == nil {
		_, err = fmt.Fprintln(w, string(b))
	}
	return err
}

// show reads one agent. The fleet also answers for the forms its own probes run
// as (source "probe:..."); those are no agents of the registry.
func (s *sources) show(ctx context.Context, name string, a *agent) error {
	err := call(ctx, s.cfg.Modules.Fleet, a, "show", name)
	switch {
	case err != nil:
		return err
	case a.Name != name:
		return errors.New("the fleet answered about another agent")
	case strings.HasPrefix(a.Source, "probe:"):
		return refusal{s.cfg.Modules.Fleet, exitNotFound, "a probe is no agent"}
	}
	return nil
}

// Answer is the answer to one question.
type Answer struct {
	Agent string `json:"agent"`
	Entry
}

func (s *sources) may(ctx context.Context, name, capability string, asJSON bool, stdout, stderr io.Writer) error {
	if !nameRe.MatchString(name) {
		return fail(exitUsage, "%q is not an agent name", name)
	}
	if !validCapability(capability) {
		return fail(exitUsage, "%q is not a capability name", capability)
	}
	var a agent
	ans := Answer{Agent: name}
	switch err := s.show(ctx, name, &a); {
	case exitOf(err) == exitNotFound:
		ans.Entry = Entry{Capability: capability, State: "unknown", Why: "the fleet has no such agent"}
	case err != nil:
		return err
	default:
		if slices.Contains([]string{"run", "files.write", "network"}, capability) {
			s.readProbes(ctx)
		}
		if strings.HasPrefix(capability, "tools:") {
			s.readSets(ctx)
		}
		ans.Entry = s.judge(a, capability)
	}
	word := "yes"
	if !ans.May {
		word = "no"
	}
	if asJSON {
		if err := printJSON(stdout, ans); err != nil {
			return err
		}
	} else {
		fmt.Fprintf(stdout, "%s: %s %s (%s): %s\n", word, name, capability, ans.State, ans.Why)
	}
	if ans.May {
		return nil
	}
	if err := emit("refused", "agent/"+name, fmt.Sprintf("%s may not %s (%s)", name, capability, ans.State),
		map[string]any{"agent": name, "capability": capability, "state": ans.State, "why": ans.Why, "asked_by": os.Getenv("KOMBINAT_ACTOR")}); err != nil {
		fmt.Fprintln(stderr, "capabilities: event:", err)
	}
	return fail(exitRefused, "refused: %s may not %s", name, capability)
}

func (s *sources) table(ctx context.Context, args []string, asJSON bool, stdout, stderr io.Writer) error {
	var agents []agent
	if len(args) == 1 {
		if !nameRe.MatchString(args[0]) {
			return fail(exitUsage, "%q is not an agent name", args[0])
		}
		var a agent
		if err := s.show(ctx, args[0], &a); exitOf(err) == exitNotFound {
			return fail(exitNotFound, "the fleet has no agent %q", args[0])
		} else if err != nil {
			return err
		}
		agents = []agent{a}
	} else {
		var doc struct {
			Agents []agent `json:"agents"`
		}
		if err := call(ctx, s.cfg.Modules.Fleet, &doc, "agents", "--all"); err != nil {
			return err
		}
		agents = doc.Agents
	}
	s.readProbes(ctx)
	s.readSets(ctx)
	problems := []string{}
	if s.probesErr != nil {
		problems = append(problems, "probes: "+s.probesErr.Error())
	}
	if s.setsErr != nil && s.cfg.Modules.Worker != "" {
		problems = append(problems, "tool sets: "+s.setsErr.Error())
	}
	rows := []Row{}
	for _, a := range agents {
		rows = append(rows, s.row(a))
	}
	if asJSON {
		return printJSON(stdout, map[string]any{"agents": rows, "problems": problems})
	}
	for _, p := range problems {
		fmt.Fprintln(stderr, "capabilities:", p)
	}
	tw := tabwriter.NewWriter(stdout, 0, 0, 2, ' ', 0)
	defer tw.Flush()
	if len(args) == 1 {
		fmt.Fprintln(tw, "CAPABILITY\tMAY\tSTATE\tBY\tWHY")
		for _, e := range rows[0].Capabilities {
			by := e.By
			if by == "" {
				by = "-"
			}
			fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\n", e.Capability, yesNo(e.May), e.State, by, e.Why)
		}
		return nil
	}
	fmt.Fprintln(tw, "AGENT\t"+strings.ToUpper(strings.Join(fixed, "\t"))+"\tALSO")
	for _, r := range rows {
		cells, also := []string{clean(r.Agent)}, []string{}
		for i, e := range r.Capabilities {
			if i < len(fixed) {
				cells = append(cells, cell(e))
			} else if e.May {
				also = append(also, e.Capability)
			}
		}
		if len(also) == 0 {
			also = []string{"-"}
		}
		fmt.Fprintln(tw, strings.Join(append(cells, clean(strings.Join(also, " "))), "\t"))
	}
	fmt.Fprintln(tw, "\nyes+ = a probe agrees, ? = nobody registered it (counts as no), ! = contradicted (counts as no); table AGENT says why")
	return nil
}

func yesNo(b bool) string {
	if b {
		return "yes"
	}
	return "no"
}

func cell(e Entry) string {
	switch {
	case e.State == "unknown":
		return "?"
	case e.State == "contradicted":
		return "!"
	case e.May && e.State == "verified":
		return "yes+"
	}
	return yesNo(e.May)
}
