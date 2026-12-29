// The worker entrypoint: it keeps the programs that read aloud and recognise (grant worker).
package main

import (
	"os"

	"kombinat/voice/src/internal/vo"
)

func main() { os.Exit(vo.Worker(os.Stdout, os.Stderr)) }
