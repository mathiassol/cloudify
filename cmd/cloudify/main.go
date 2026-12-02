// Command cloudify is the Cloudify CLI.
package main

import (
	"os"

	"github.com/mathiassol/cloudify/internal/cli"
)

func main() { os.Exit(cli.Execute()) }
