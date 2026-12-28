// The cli entrypoint of the policies module: the same questions as commands.
package main

import (
	"os"

	"kombinat/policies/src/internal/po"
)

func main() { os.Exit(po.CLI(os.Args[1:], os.Stdout, os.Stderr)) }
