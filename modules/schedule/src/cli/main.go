// The schedule module's cli entrypoint: approved proposals laid out over the
// day under the pace, the hours and the human's pins, sent to the worker only
// when the mode says auto. The logic lives in src/internal/sc.
package main

import (
	"os"

	"kombinat/schedule/src/internal/sc"
)

func main() { os.Exit(sc.Main(os.Args[1:], os.Stdin, os.Stdout, os.Stderr)) }
