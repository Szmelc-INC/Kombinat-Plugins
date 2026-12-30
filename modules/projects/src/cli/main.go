// Command cli is the projects command line.
package main

import (
	"os"

	"kombinat/projects/src/internal/pj"
)

func main() { os.Exit(pj.CLI(os.Args[1:], os.Stdin, os.Stdout, os.Stderr)) }
