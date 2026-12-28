// The worker entrypoint: it keeps the program that reads answers aloud (grant worker).
package main

import (
	"os"

	"kombinat/voice/src/internal/vo"
)

func main() { os.Exit(vo.Speaker(os.Stdout, os.Stderr)) }
