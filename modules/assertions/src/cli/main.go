// The cli entrypoint of the assertions module: commands for people and scripts.
package main

import (
	"os"

	"kombinat/assertions/src/internal/as"
)

func main() { os.Exit(as.CLI(os.Args[1:], os.Stdout, os.Stderr)) }
