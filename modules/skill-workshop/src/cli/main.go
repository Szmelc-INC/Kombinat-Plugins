// The cli entrypoint of the skill-workshop module.
package main

import (
	"os"

	"kombinat/skill-workshop/src/internal/sw"
)

func main() { os.Exit(sw.CLI(os.Args[1:], os.Stdin, os.Stdout, os.Stderr)) }
