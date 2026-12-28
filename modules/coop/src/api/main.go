// The api entrypoint of the coop module: it answers one JSON request from stdin with one JSON document.
package main

import (
	"os"

	"kombinat/coop/src/internal/co"
)

func main() { os.Exit(co.API(os.Stdin, os.Stdout)) }
