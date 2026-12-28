// The api entrypoint of the assertions module: it answers one JSON request from stdin with one JSON document.
package main

import (
	"os"

	"kombinat/assertions/src/internal/as"
)

func main() { os.Exit(as.API(os.Stdin, os.Stdout, os.Stderr)) }
