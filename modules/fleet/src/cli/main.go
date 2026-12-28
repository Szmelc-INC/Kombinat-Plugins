// The fleet module's cli entrypoint: the agent registry and its views.
// The logic lives in src/internal/fl.
package main

import (
	"os"

	"kombinat/fleet/src/internal/fl"
)

func main() { os.Exit(fl.Main(os.Args[1:], os.Stdout, os.Stderr)) }
