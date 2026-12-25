// The cli entrypoint of the sessions module: it turns VERB ARGS into the same requests as the api entrypoint.
package main

import (
	"os"

	"kombinat/sessions/src/internal/ses"
)

func main() { os.Exit(ses.CLI(os.Args[1:], os.Stdout, os.Stderr)) }
