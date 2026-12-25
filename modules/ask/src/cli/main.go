// Command cli is the ask command line.
package main

import (
	"os"

	"kombinat/ask/src/internal/ak"
)

func main() { os.Exit(ak.CLI(os.Args[1:], os.Stdin, os.Stdout, os.Stderr)) }
