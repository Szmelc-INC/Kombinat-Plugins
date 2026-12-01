package base

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// Program is the name of the installed binary.
const Program = "kombinat-tui"

// Exit codes.
const (
	OK       = 0
	Failure  = 1
	BadUsage = 2
)

// Flag is one option.
type Flag struct{ Name, Arg, Help string }

// Command is one subcommand; help and completions are generated from this list.
type Command struct {
	Name, Args, Help string
	Flags            []Flag
	Values           []string // values of the first argument
}

// Commands is the whole command line.
var Commands = []Command{
	{Name: "open", Args: "[PLACE]", Help: "Open the interface (the default command)", Values: Places, Flags: []Flag{{"--lang", "en|pl", "Language for this session"}}},
	{Name: "snapshot", Args: "[PLACE]", Help: "Print one frame of a place and exit; needs no terminal", Values: Places, Flags: []Flag{
		{"--lang", "en|pl", "Language of the frame"}, {"--width", "N", "Columns, 20 to 500 (default 100)"}, {"--height", "N", "Rows, 8 to 200 (default 30)"}}},
	{Name: "greet", Help: "One line about what waits for you; silent while the core is down", Flags: []Flag{{"--lang", "en|pl", "Language of the line"}}},
	{Name: "status", Help: "Whether the core and this module run"},
	{Name: "keys", Help: "List the keys", Flags: []Flag{{"--lang", "en|pl", "Language of the list"}}},
	{Name: "config", Help: "Print the effective configuration as JSON"},
	{Name: "shell", Args: "SHELL", Help: "Print shell shortcuts and the greeting hook", Values: []string{"bash", "zsh", "fish"}},
	{Name: "completion", Args: "SHELL", Help: "Print a completion script", Values: []string{"bash", "zsh", "fish"}},
	{Name: "version", Help: "Print the version"},
	{Name: "help", Args: "[COMMAND]", Help: "Show help"},
}

// Globals are flags every command takes.
var Globals = []Flag{
	{"--json", "", "Print data as JSON"},
	{"--no-color", "", "Plain output without colors (also NO_COLOR)"},
	{"--root", "DIR", "Kombinat root (also KOMBINAT_ROOT; default ~/.kombinat)"},
	{"--help", "", "Show help (also -h)"},
}

// Options is a parsed command line.
type Options struct {
	Command       string
	Args          []string
	JSON, NoColor bool
	Root, Lang    string
	Width, Height int
}

// Screen runs the commands that draw; nil in the cli entrypoint.
type Screen func(o Options, out io.Writer) error

// Main runs one command line and returns the exit code.
func Main(args []string, screen Screen, out, errOut io.Writer) int {
	o, help, err := parse(args)
	color := !o.NoColor && os.Getenv("NO_COLOR") == "" && isTerminal(out)
	if err != nil {
		fmt.Fprintf(errOut, "%s: %v\nRun '%s help'.\n", Program, err, Program)
		return BadUsage
	}
	if help {
		Help(out, o.Command, color)
		return OK
	}
	if err := run(o, screen, out, color); err != nil {
		if o.JSON {
			_ = json.NewEncoder(out).Encode(map[string]any{"ok": false, "error": err.Error()})
		}
		fmt.Fprintf(errOut, "%s: %v\n", Program, err)
		var u usageError
		if errors.As(err, &u) {
			return BadUsage
		}
		return Failure
	}
	return OK
}

type usageError string

func (u usageError) Error() string { return string(u) }

func parse(args []string) (o Options, help bool, err error) {
	o.Width, o.Height = 100, 30
	var pos []string
	for i := 0; i < len(args); i++ {
		name, value, inline := strings.Cut(args[i], "=")
		if !strings.HasPrefix(name, "-") {
			pos = append(pos, args[i])
			continue
		}
		next := func() string {
			if inline {
				return value
			}
			if i+1 >= len(args) {
				err = fmt.Errorf("%s needs a value", name)
				return ""
			}
			i++
			return args[i]
		}
		switch name {
		case "--json":
			o.JSON = true
		case "--no-color":
			o.NoColor = true
		case "-h", "--help":
			help = true
		case "--root":
			o.Root = next()
		case "--lang":
			if o.Lang = next(); err == nil && o.Lang != "en" && o.Lang != "pl" {
				err = fmt.Errorf("--lang must be en or pl")
			}
		case "--width":
			o.Width, err = number(next(), "--width", 20, 500, err)
		case "--height":
			o.Height, err = number(next(), "--height", 8, 200, err)
		default:
			err = fmt.Errorf("unknown flag %s", name)
		}
		if err != nil {
			return
		}
	}
	o.Command = "open"
	if len(pos) > 0 {
		o.Command, o.Args = pos[0], pos[1:]
	}
	if o.Command == "help" {
		help = true
		o.Command = ""
		if len(o.Args) > 0 {
			o.Command = o.Args[0]
		}
	} else if help && len(pos) == 0 {
		o.Command = ""
	}
	if o.Command == "" {
		return
	}
	cmd := find(o.Command)
	if cmd == nil {
		return o, help, fmt.Errorf("unknown command: %s", Line(o.Command))
	}
	if help {
		return
	}
	if len(o.Args) > 1 || (len(o.Args) > 0 && cmd.Args == "") {
		return o, help, fmt.Errorf("%s: too many arguments", cmd.Name)
	}
	if len(o.Args) == 0 && cmd.Args != "" && !strings.HasPrefix(cmd.Args, "[") {
		return o, help, fmt.Errorf("%s needs %s", cmd.Name, cmd.Args)
	}
	if len(o.Args) == 1 && len(cmd.Values) > 0 {
		for _, v := range cmd.Values {
			if v == o.Args[0] {
				return
			}
		}
		return o, help, fmt.Errorf("%s: want one of %s", cmd.Name, strings.Join(cmd.Values, ", "))
	}
	return
}

func number(s, name string, lo, hi int, err error) (int, error) {
	if err != nil {
		return 0, err
	}
	n, e := strconv.Atoi(s)
	if e != nil || n < lo || n > hi {
		return 0, fmt.Errorf("%s must be a number from %d to %d", name, lo, hi)
	}
	return n, nil
}

func find(name string) *Command {
	for i := range Commands {
		if Commands[i].Name == name {
			return &Commands[i]
		}
	}
	return nil
}

// RootDir resolves the Kombinat root.
func RootDir(o Options) string {
	if o.Root != "" {
		return o.Root
	}
	if r := os.Getenv("KOMBINAT_ROOT"); r != "" {
		return r
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".kombinat")
}

func run(o Options, screen Screen, out io.Writer, color bool) error {
	switch o.Command {
	case "version":
		if o.JSON {
			return json.NewEncoder(out).Encode(map[string]string{"name": Program, "version": Version})
		}
		fmt.Fprintf(out, "%s %s\n", Program, Version)
		return nil
	case "completion":
		_, err := io.WriteString(out, Completion(o.Args[0]))
		return err
	case "shell":
		_, err := io.WriteString(out, Shell(o.Args[0]))
		return err
	case "keys":
		locale, rows := lang(o, Defaults()), [][2]string{}
		for _, k := range Keys(LoadTexts(locale)) {
			rows = append(rows, k)
		}
		if o.JSON {
			return json.NewEncoder(out).Encode(rows)
		}
		table(out, rows, color)
		return nil
	case "config":
		var cfg Config
		var err error
		// Inside a module run the core hands the config over; the binary asks the core.
		if raw, ok := os.LookupEnv("KOMBINAT_CONFIG"); ok {
			cfg, err = ParseConfig([]byte(raw))
		} else if cfg, err = NewClient(RootDir(o)).Ready(); errors.Is(err, ErrOffline) || errors.Is(err, ErrDisabled) {
			cfg, err = Defaults(), nil
		}
		if err != nil {
			return err
		}
		enc := json.NewEncoder(out)
		enc.SetIndent("", "  ")
		return enc.Encode(cfg)
	}
	if screen == nil {
		return usageError(o.Command + " needs the " + Program + " binary (MODULE.md, Setup)")
	}
	c := NewClient(RootDir(o))
	switch o.Command {
	case "status":
		_, err := c.Ready()
		if o.JSON && err == nil {
			return json.NewEncoder(out).Encode(map[string]any{"ok": true, "root": c.Root})
		}
		if err == nil {
			fmt.Fprintf(out, "core: running\n%s: running\nroot: %s\n", Name, c.Root)
		}
		return err
	case "greet":
		return greet(c, o, out)
	}
	return screen(o, out)
}

func lang(o Options, cfg Config) string {
	if o.Lang != "" {
		return o.Lang
	}
	return cfg.UI.Locale
}

// greet is the shell hook: it must never slow down or break a new shell, so every problem is silence.
func greet(c *Client, o Options, out io.Writer) error {
	cfg, err := c.Ready()
	if err != nil {
		return nil
	}
	mods, err := c.Modules()
	if err != nil {
		return nil
	}
	var got struct {
		Pending int `json:"pending"`
	}
	if Running(mods, "approvals") {
		_ = c.API("approvals", map[string]any{"op": "list", "state": "pending", "limit": 1}, &got)
	}
	running, failed := 0, 0
	for _, m := range mods {
		if m.Status == "running" {
			running++
		}
	}
	events, _ := c.Events(0, cfg.UI.LogLimit)
	for _, e := range events {
		if e.Failed() {
			failed++
		}
	}
	if o.JSON {
		return json.NewEncoder(out).Encode(map[string]int{"pending": got.Pending, "running": running, "modules": len(mods), "failures": failed})
	}
	fmt.Fprintln(out, LoadTexts(lang(o, cfg)).T("greet", "pending", strconv.Itoa(got.Pending), "running", strconv.Itoa(running),
		"modules", strconv.Itoa(len(mods)), "failures", strconv.Itoa(failed)))
	return nil
}

// Keys lists the keys with their meaning.
func Keys(t Texts) [][2]string {
	var out [][2]string
	for _, k := range [][2]string{
		{"1-6, tab, shift+tab", "key.places"}, {"j/k, up/down, g/G", "key.move"}, {"enter", "key.open"}, {"esc, q", "key.back"},
		{": or ctrl+k", "key.palette"}, {"?", "key.manual"}, {"ctrl+r", "key.refresh"}, {"/", "key.filter"},
		{"e x s", "key.lifecycle"}, {"r", "key.run"}, {"d", "key.docs"}, {"a", "key.add"}, {"< >", "key.status"}, {"c", "key.comment"},
		{"a r w", "key.stamp"}, {"f", "key.failures"}, {"ctrl+c", "key.quit"},
	} {
		out = append(out, [2]string{k[0], t.T(k[1])})
	}
	return out
}

// Help prints the help of one command, or of all.
func Help(out io.Writer, name string, color bool) {
	b := func(s string) string { return paint("1", s, color) }
	if cmd := find(name); cmd != nil {
		fmt.Fprintf(out, "%s - %s\n\n%s\n  %s %s\n", b(Program+" "+cmd.Name), cmd.Help, b("Usage"), Program, strings.TrimSpace(cmd.Name+" [flags] "+cmd.Args))
		if len(cmd.Values) > 0 {
			fmt.Fprintf(out, "\n%s\n  %s\n", b(strings.Trim(cmd.Args, "[]")), strings.Join(cmd.Values, ", "))
		}
		if len(cmd.Flags) > 0 {
			fmt.Fprintf(out, "\n%s\n", b("Flags"))
			table(out, flagRows(cmd.Flags), color)
		}
	} else {
		fmt.Fprintf(out, "%s - Kombinat in a terminal\n\n%s\n  %s [global flags] [command] [args]\n\n%s\n", b(Program), b("Usage"), Program, b("Commands"))
		var rows [][2]string
		for _, c := range Commands {
			rows = append(rows, [2]string{strings.TrimSpace(c.Name + " " + c.Args), c.Help})
		}
		table(out, rows, color)
	}
	fmt.Fprintf(out, "\n%s\n", b("Global flags"))
	table(out, flagRows(Globals), color)
	fmt.Fprintf(out, "\nExit codes: 0 done, 1 runtime error, 2 usage error.\n")
}

func flagRows(flags []Flag) [][2]string {
	var rows [][2]string
	for _, f := range flags {
		rows = append(rows, [2]string{strings.TrimSpace(f.Name + " " + f.Arg), f.Help})
	}
	return rows
}

func table(out io.Writer, rows [][2]string, color bool) {
	w := 0
	for _, r := range rows {
		w = max(w, len(r[0]))
	}
	for _, r := range rows {
		fmt.Fprintf(out, "  %s%s  %s\n", paint("36", r[0], color), strings.Repeat(" ", w-len(r[0])), r[1])
	}
}

func paint(style, s string, color bool) string {
	if !color {
		return s
	}
	return "\x1b[" + style + "m" + s + "\x1b[0m"
}

func isTerminal(w io.Writer) bool {
	f, ok := w.(*os.File)
	if !ok {
		return false
	}
	st, err := f.Stat()
	return err == nil && st.Mode()&os.ModeCharDevice != 0
}

// Completion generates one completion script from Commands.
func Completion(shell string) string {
	var names, globals []string
	for _, c := range Commands {
		names = append(names, c.Name)
	}
	for _, f := range Globals {
		globals = append(globals, f.Name)
	}
	var b strings.Builder
	switch shell {
	case "bash":
		fmt.Fprintf(&b, "# bash completion for %s; generated by '%s completion bash'.\n_kombinat_tui() {\n  local cur=${COMP_WORDS[COMP_CWORD]} cmd=\"\" w words=%q\n", Program, Program, strings.Join(names, " "))
		b.WriteString("  for w in \"${COMP_WORDS[@]:1:COMP_CWORD-1}\"; do\n    case $w in -*) ;; *) cmd=$w; break ;; esac\n  done\n  case $cmd in\n")
		for _, c := range Commands {
			fmt.Fprintf(&b, "    %s) words=%q ;;\n", c.Name, strings.Join(append(append([]string{}, values(c, names)...), flagNames(c)...), " "))
		}
		fmt.Fprintf(&b, "  esac\n  mapfile -t COMPREPLY < <(compgen -W \"$words %s\" -- \"$cur\")\n}\ncomplete -F _kombinat_tui %s\n", strings.Join(globals, " "), Program)
	case "zsh":
		fmt.Fprintf(&b, "#compdef %s\n# zsh completion; generated by '%s completion zsh'.\nlocal -a commands words\ncommands=(\n", Program, Program)
		for _, c := range Commands {
			fmt.Fprintf(&b, "  '%s:%s'\n", c.Name, strings.ReplaceAll(strings.ReplaceAll(c.Help, "'", ""), ":", ""))
		}
		b.WriteString(")\nif (( CURRENT == 2 )) && [[ $words[2] != -* ]]; then\n  _describe command commands\n  return\nfi\ncase $words[2] in\n")
		for _, c := range Commands {
			fmt.Fprintf(&b, "  %s) compadd -- %s ;;\n", c.Name, strings.Join(append(append(append([]string{}, values(c, names)...), flagNames(c)...), globals...), " "))
		}
		b.WriteString("esac\n")
		return strings.Replace(b.String(), "local -a commands words\n", "local -a commands\n", 1)
	case "fish":
		fmt.Fprintf(&b, "# fish completion for %s; generated by '%s completion fish'.\ncomplete -c %s -f\n", Program, Program, Program)
		for _, c := range Commands {
			fmt.Fprintf(&b, "complete -c %s -n __fish_use_subcommand -a %s -d %q\n", Program, c.Name, c.Help)
			if v := values(c, names); len(v) > 0 {
				fmt.Fprintf(&b, "complete -c %s -n '__fish_seen_subcommand_from %s' -a %q\n", Program, c.Name, strings.Join(v, " "))
			}
			for _, f := range c.Flags {
				fmt.Fprintf(&b, "complete -c %s -n '__fish_seen_subcommand_from %s' -l %s -x -d %q\n", Program, c.Name, f.Name[2:], f.Help)
			}
		}
		for _, f := range Globals {
			arg := ""
			if f.Arg != "" {
				arg = " -r"
			}
			fmt.Fprintf(&b, "complete -c %s -l %s%s -d %q\n", Program, f.Name[2:], arg, f.Help)
		}
	}
	return b.String()
}

func values(c Command, names []string) []string {
	if c.Name == "help" {
		return names
	}
	return c.Values
}

func flagNames(c Command) []string {
	var out []string
	for _, f := range c.Flags {
		out = append(out, f.Name)
	}
	return out
}

// Shell is the opt-in shortcuts file: short wrappers and a greeting in new interactive shells. The greeting
// goes through a pipe: on a terminal the drawing library asks for its background color and would eat keys.
func Shell(shell string) string {
	if shell == "fish" {
		return `# Kombinat shortcuts; load with: kombinat-tui shell fish | source
function kt --wraps kombinat-tui; kombinat-tui $argv; end
function kti; kombinat-tui open inbox; end
function ktw; kombinat-tui open work; end
function ktl; kombinat-tui open log; end
if status is-interactive; and not set -q KOMBINAT_GREETED
    set -gx KOMBINAT_GREETED 1
    kombinat-tui greet 2>/dev/null | cat
end
`
	}
	return `# Kombinat shortcuts; load with: eval "$(kombinat-tui shell ` + shell + `)"
kt() { kombinat-tui "$@"; }
kti() { kombinat-tui open inbox; }
ktw() { kombinat-tui open work; }
ktl() { kombinat-tui open log; }
if [[ $- == *i* && -z ${KOMBINAT_GREETED:-} ]]; then
  export KOMBINAT_GREETED=1
  kombinat-tui greet 2>/dev/null | cat
fi
`
}
