// The api entrypoint of the skills module: it answers one JSON request from stdin with one JSON document.
package main

import (
	"os"

	"kombinat/skills/src/internal/sk"
)

func main() { os.Exit(sk.API(os.Stdin, os.Stdout)) }
