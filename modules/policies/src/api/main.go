// The api entrypoint of the policies module: it answers one JSON request from stdin with one JSON document.
package main

import (
	"os"

	"kombinat/policies/src/internal/po"
)

func main() { os.Exit(po.API(os.Stdin, os.Stdout)) }
