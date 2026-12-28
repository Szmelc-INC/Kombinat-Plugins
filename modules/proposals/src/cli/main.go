// The proposals module's cli entrypoint: proposals, the human's verdicts on
// them, and the proposer that reads capped digests and thinks up new ones.
// The logic lives in src/internal/pr.
package main

import (
	"os"

	"kombinat/proposals/src/internal/pr"
)

func main() { os.Exit(pr.Main(os.Args[1:], os.Stdin, os.Stdout, os.Stderr)) }
