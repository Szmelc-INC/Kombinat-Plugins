// Command api answers one JSON request on stdin.
package main

import (
	"os"

	"kombinat/review/src/internal/rv"
)

func main() { os.Exit(rv.API(os.Stdin, os.Stdout)) }
