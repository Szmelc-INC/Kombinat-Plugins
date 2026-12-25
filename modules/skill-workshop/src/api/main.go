// The api entrypoint of the skill-workshop module: it answers one JSON request from stdin with one JSON document.
package main

import (
	"os"

	"kombinat/skill-workshop/src/internal/sw"
)

func main() { os.Exit(sw.API(os.Stdin, os.Stdout)) }
