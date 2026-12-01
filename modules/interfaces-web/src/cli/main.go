// Command cli prints one-time login links for the web interface.
//
// Mesh:       kombinat module run interfaces-web -- link
// Standalone: KOMBINAT_DATA=/abs/dir go run ./src/cli link
package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"kombinat/interfaces-web/src/auth"
)

const usage = `interfaces-web — the web interface's helper.

Usage: interfaces-web COMMAND [--json]
  link     print a one-time login link
  status   print whether the web server has started and where
  help     this text
`

func main() {
	os.Exit(run(os.Args[1:]))
}

func run(args []string) int {
	asJSON := false
	var pos []string
	for _, a := range args {
		if a == "--json" {
			asJSON = true
		} else {
			pos = append(pos, a)
		}
	}
	if len(pos) == 0 || pos[0] == "help" || pos[0] == "--help" || pos[0] == "-h" {
		fmt.Print(usage)
		return 0
	}
	if len(pos) != 1 || (pos[0] != "link" && pos[0] != "status") {
		fmt.Fprint(os.Stderr, "interfaces-web: unknown command or argument\n"+usage)
		return 2
	}
	data := os.Getenv("KOMBINAT_DATA")
	if !filepath.IsAbs(data) {
		fmt.Fprintln(os.Stderr, "interfaces-web: KOMBINAT_DATA must be an absolute directory")
		return 1
	}
	var rt struct {
		URL string `json:"url"`
	}
	b, err := os.ReadFile(filepath.Join(data, "ui.json"))
	if err == nil {
		err = json.Unmarshal(b, &rt)
	}
	if err != nil || rt.URL == "" {
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			fmt.Fprintln(os.Stderr, "interfaces-web: ui.json:", err)
		} else {
			fmt.Fprintln(os.Stderr, "interfaces-web: the web server has not started (see MODULE.md, Setup)")
		}
		return 1
	}
	out := rt.URL
	if pos[0] == "link" {
		// The server applies login_seconds; this lifetime only bounds what stays on disk.
		code, err := auth.Store{Dir: filepath.Join(data, "logins"), TTL: time.Hour}.New()
		if err != nil {
			fmt.Fprintln(os.Stderr, "interfaces-web:", err)
			return 1
		}
		out += "/#login=" + code
		if err := emit(); err != nil {
			fmt.Fprintln(os.Stderr, "interfaces-web: event not written:", err)
		}
	}
	if asJSON {
		b, _ := json.Marshal(map[string]string{"url": out})
		out = string(b)
	}
	fmt.Println(out)
	return 0
}

func emit() error {
	file := os.Getenv("KOMBINAT_EVENTS")
	if file == "" {
		return nil
	}
	f, err := os.OpenFile(file, os.O_APPEND|os.O_WRONLY|os.O_CREATE, 0o600)
	if err != nil {
		return err
	}
	_, err = f.WriteString(`{"action":"interfaces-web.link","subject":"interfaces-web","summary":"one-time login link made","payload":{}}` + "\n")
	return errors.Join(err, f.Close())
}
