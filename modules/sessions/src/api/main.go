// The api entrypoint of the sessions module: it answers one JSON request from stdin with one JSON document.
package main

import (
	"os"

	"kombinat/sessions/src/internal/ses"
)

func main() { os.Exit(ses.API(os.Stdin, os.Stdout)) }
