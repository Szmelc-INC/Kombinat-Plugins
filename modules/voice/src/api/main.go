// Command api answers one JSON request on stdin.
package main

import (
	"os"

	"kombinat/voice/src/internal/vo"
)

func main() { os.Exit(vo.API(os.Stdin, os.Stdout)) }
