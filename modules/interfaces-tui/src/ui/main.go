// Command ui is the terminal interface, installed as kombinat-tui.
//
// KOMBINAT_ROOT=$PWD bin/interfaces-tui
package main

import (
	"os"

	"kombinat/interfaces-tui/src/base"
	"kombinat/interfaces-tui/src/term"
)

func main() {
	os.Exit(base.Main(os.Args[1:], term.Screen, os.Stdout, os.Stderr))
}
