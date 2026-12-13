// Command actindo is the command-line client for coreAI.
package main

import (
	"os"

	"github.com/actindo/actindo-cli/internal/cli"
)

func main() {
	os.Exit(cli.Main(os.Args[1:]))
}
