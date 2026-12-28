// The worker entrypoint: it asks the model and carries out confirmed actions while kombinat serve runs (grant worker).
package main

import (
	"os"

	"kombinat/assistant/src/internal/as"
)

func main() { os.Exit(as.Engine(os.Stdout, os.Stderr)) }
