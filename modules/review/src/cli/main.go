// Command cli is the review command line.
package main

import (
	"os"

	"kombinat/review/src/internal/rv"
)

func main() { os.Exit(rv.CLI(os.Args[1:], os.Stdin, os.Stdout, os.Stderr)) }
