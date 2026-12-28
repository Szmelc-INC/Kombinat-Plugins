// The worker entrypoint of the coop module: it keeps the connections to the paired instances while kombinat serve runs (grant worker).
package main

import (
	"os"

	"kombinat/coop/src/internal/co"
)

func main() { os.Exit(co.Serve(os.Stdout, os.Stderr)) }
