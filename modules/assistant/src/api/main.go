// Command api answers one JSON request on stdin.
package main

import (
	"os"

	"kombinat/assistant/src/internal/as"
)

func main() { os.Exit(as.API(os.Stdin, os.Stdout)) }
