// The dispatcher module's cli entrypoint: who does the work. It picks the
// agent for each job with a score shown part by part, queues it at the
// worker and retries on another agent. The logic lives in src/internal/dp.
package main

import (
	"os"

	"kombinat/dispatcher/src/internal/dp"
)

func main() { os.Exit(dp.Main(os.Args[1:], os.Stdin, os.Stdout, os.Stderr)) }
