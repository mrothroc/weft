// Command cli-test-build-context preserves the actual invoking Go build configuration.
package main

import (
	"os"
	"wefthq.dev/weft/internal/testutil/cliartifact"
)

func main() { os.Exit(cliartifact.RunGoCommand(os.Args[1:])) }
