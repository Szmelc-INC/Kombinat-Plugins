// Command cli is the assistant's command line.
package main

import (
	"os"

	"kombinat/assistant/src/internal/as"
)

func main() { os.Exit(as.CLI(os.Args[1:], os.Stdin, os.Stdout, os.Stderr)) }
