// The discord module's cli entrypoint: what the bot does right now and whether it is set up.
package main

import (
	"os"

	"kombinat/discord/src/internal/dc"
)

func main() { os.Exit(dc.Main(os.Args[1:], os.Stdout, os.Stderr)) }
