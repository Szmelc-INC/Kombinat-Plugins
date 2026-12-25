// The api entrypoint of the workflows module: it answers one JSON request from stdin with one JSON document.
package main

import (
	"os"

	"kombinat/workflows/src/internal/wf"
)

func main() { os.Exit(wf.API(os.Stdin, os.Stdout)) }
