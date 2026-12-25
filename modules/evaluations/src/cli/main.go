// The cli entrypoint of the evaluations module: commands for people and scripts, and the scheduled tick.
package main

import (
	"os"

	"kombinat/evaluations/src/internal/ev"
)

func main() { os.Exit(ev.CLI(os.Args[1:], os.Stdout, os.Stderr)) }
