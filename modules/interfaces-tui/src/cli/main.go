// Command cli is the helper inside a module run: help, keys, config, shell and
// completion texts. The interface itself is src/ui, a program of its own.
//
// Mesh:       kombinat module run interfaces-tui -- keys
// Standalone: go run ./src/cli keys
package main

import (
	"os"

	"kombinat/interfaces-tui/src/base"
)

func main() {
	args := os.Args[1:]
	if len(args) == 0 {
		args = []string{"help"}
	}
	os.Exit(base.Main(args, nil, os.Stdout, os.Stderr))
}
