// The worker entrypoint of the sessions module: it watches the sessions while kombinat serve runs (grant worker).
package main

import (
	"os"

	"kombinat/sessions/src/internal/ses"
)

func main() { os.Exit(ses.Watch(os.Stdout, os.Stderr)) }
