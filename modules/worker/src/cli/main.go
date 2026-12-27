// The worker module's cli entrypoint: queue, inspect and cancel jobs, run
// what can start once. The logic lives in src/internal/wk.
package main

import (
	"os"

	"kombinat/worker/src/internal/wk"
)

func main() { os.Exit(wk.Main(os.Args[1:], os.Stdin, os.Stdout, os.Stderr)) }
