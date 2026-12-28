// The cli entrypoint of the coop module: it turns VERB ARGS into the same requests as the api entrypoint.
package main

import (
	"os"

	"kombinat/coop/src/internal/co"
)

func main() { os.Exit(co.CLI(os.Args[1:], os.Stdin, os.Stdout, os.Stderr)) }
