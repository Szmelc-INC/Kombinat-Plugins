package dc

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"
)

const (
	exitOK       = 0
	exitInternal = 1
	exitUsage    = 2
	exitConfig   = 5
)

const help = `discord — a two-way channel for the owner in Discord; the bot itself runs under kombinat serve

  status    what the bot does right now
  check     whether the settings and the token file are complete (nothing is sent)
  config    the merged config as JSON

  --json before the command prints JSON. Exit codes: 0 ok, 1 internal, 2 usage, 5 config.
`

// silent is how long after its last sign of life the bot counts as stopped.
const silent = 70 * time.Second

// Main is the cli entrypoint. It never opens a connection and never prints the token.
func Main(args []string, stdout, stderr io.Writer) int {
	asJSON := false
	if len(args) > 0 && args[0] == "--json" {
		asJSON, args = true, args[1:]
	}
	if len(args) == 0 || args[0] == "help" || args[0] == "--help" || args[0] == "-h" {
		fmt.Fprint(stdout, help)
		return exitOK
	}
	if len(args) != 1 {
		fmt.Fprintf(stderr, "discord: %s takes no arguments\n", args[0])
		return exitUsage
	}
	cfg, err := LoadConfig(os.Getenv("KOMBINAT_CONFIG"))
	data := os.Getenv("KOMBINAT_DATA")
	show := func(v any, text func()) {
		if asJSON {
			_ = json.NewEncoder(stdout).Encode(v)
		} else {
			text()
		}
	}
	switch args[0] {
	case "status":
		st := status{}
		if raw, err := os.ReadFile(filepath.Join(data, "status.json")); err == nil && data != "" && json.Unmarshal(raw, &st) != nil {
			fmt.Fprintln(stderr, "discord: status.json cannot be read")
			return exitInternal
		}
		if time.Since(st.Seen) > silent {
			st.State, st.Detail = "stopped", ""
		}
		show(st, func() {
			line := st.State
			if st.Detail != "" {
				line += ": " + st.Detail
			}
			fmt.Fprintf(stdout, "%s\nmessages sent: %d, commands: %d, ignored: %d\n", line, st.Sent, st.Commands, st.Ignored)
			if st.LastError != "" {
				fmt.Fprintf(stdout, "last problem: %s\n", st.LastError)
			}
		})
		return exitOK
	case "check":
		problems := []string{}
		if err != nil {
			problems = append(problems, err.Error())
		} else {
			problems = append(problems, cfg.Missing()...)
		}
		if _, err := readToken(data); err != nil {
			problems = append(problems, err.Error())
		}
		show(map[string]any{"ok": len(problems) == 0, "problems": problems}, func() {
			for _, p := range problems {
				fmt.Fprintln(stdout, "✗", p)
			}
			if len(problems) == 0 {
				fmt.Fprintln(stdout, "✓ settings and token file are complete")
			}
		})
		if len(problems) > 0 {
			return exitConfig
		}
		return exitOK
	case "config":
		if err != nil {
			fmt.Fprintln(stderr, "discord:", err)
			return exitConfig
		}
		_ = json.NewEncoder(stdout).Encode(cfg)
		return exitOK
	}
	fmt.Fprintf(stderr, "discord: unknown command %q (see help)\n", args[0])
	return exitUsage
}
