//go:build unix

package main

import (
	"fmt"
	"os"
	"wefthq.dev/weft/test/e2e/internal/dispatchdeadlinefixture"
)

func main() {
	if err := dispatchdeadlinefixture.RunEngine(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
