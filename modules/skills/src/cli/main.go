// The cli entrypoint of the skills module: it turns VERB ARGS into the same requests as the api entrypoint.
package main

import (
	"os"

	"kombinat/skills/src/internal/sk"
)

func main() { os.Exit(sk.CLI(os.Args[1:], os.Stdout, os.Stderr)) }
