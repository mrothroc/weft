//go:build unix

package main

import (
	"fmt"
	"os"
	"wefthq.dev/weft/test/e2e/internal/dispatchdeadlinefixture"
)

func main() {
	if len(os.Args) != 2 {
		fmt.Fprintln(os.Stderr, "driver requires configuration path")
		os.Exit(2)
	}
	if err := dispatchdeadlinefixture.RunDriver(os.Args[1]); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
