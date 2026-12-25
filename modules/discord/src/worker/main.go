// The discord module's worker entrypoint: the bot itself, kept running by kombinat serve.
package main

import (
	"os"

	"kombinat/discord/src/internal/dc"
)

func main() { os.Exit(dc.Daemon(os.Stderr)) }
