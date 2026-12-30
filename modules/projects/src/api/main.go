// Command api answers one JSON request on stdin.
package main

import (
	"os"

	"kombinat/projects/src/internal/pj"
)

func main() { os.Exit(pj.API(os.Stdin, os.Stdout)) }
