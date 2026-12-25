// The cli entrypoint of the workflows module: it turns VERB ARGS into the same requests as the api entrypoint.
package main

import (
	"os"

	"kombinat/workflows/src/internal/wf"
)

func main() { os.Exit(wf.CLI(os.Args[1:], os.Stdin, os.Stdout, os.Stderr)) }
