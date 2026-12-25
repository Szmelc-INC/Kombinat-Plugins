// Command api answers one JSON request on stdin.
package main

import (
	"os"

	"kombinat/ask/src/internal/ak"
)

func main() { os.Exit(ak.API(os.Stdin, os.Stdout)) }
