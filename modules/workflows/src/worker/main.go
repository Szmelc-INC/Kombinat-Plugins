// The worker entrypoint of the workflows module: it moves runs on while kombinat serve runs (grant worker).
package main

import (
	"os"

	"kombinat/workflows/src/internal/wf"
)

func main() { os.Exit(wf.Engine(os.Stdout, os.Stderr)) }
