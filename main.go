// baton: hand work from one coding agent to another, each run in a bubblewrap sandbox.
package main

import (
	"os"

	"github.com/nochinsky/baton/internal/cli"
)

func main() {
	os.Exit(cli.Main(os.Args[1:]))
}
