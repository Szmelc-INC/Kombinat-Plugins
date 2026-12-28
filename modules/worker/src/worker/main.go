// The worker module's worker entrypoint: the loop the core supervises under
// kombinat serve (grant worker, DECISIONS.md 36 and 41).
package main

import (
	"os"

	"kombinat/worker/src/internal/wk"
)

func main() { os.Exit(wk.Daemon(os.Stdout, os.Stderr)) }
