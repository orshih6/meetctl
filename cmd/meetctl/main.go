// Command meetctl records in-person meetings and turns them into a
// transcript with speaker names and notes. See `meetctl --help`.
package main

import (
	"os"

	"github.com/orshih6/meetctl/internal/cli"
)

func main() {
	if err := cli.Execute(); err != nil {
		os.Exit(1)
	}
}
