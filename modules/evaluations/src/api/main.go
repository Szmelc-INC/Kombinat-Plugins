// The api entrypoint of the evaluations module: it answers one JSON request from stdin with one JSON document.
package main

import (
	"os"

	"kombinat/evaluations/src/internal/ev"
)

func main() { os.Exit(ev.API(os.Stdin, os.Stdout, os.Stderr)) }
