// Command cli is the voice command line.
package main

import (
	"os"

	"kombinat/voice/src/internal/vo"
)

func main() { os.Exit(vo.CLI(os.Args[1:], os.Stdout, os.Stderr)) }
