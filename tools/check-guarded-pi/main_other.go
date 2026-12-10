//go:build !unix

package main

import (
	"fmt"
	"os"
)

func main() {
	fmt.Fprintln(os.Stderr, "check-guarded-pi: only Unix hosts are supported")
	os.Exit(2)
}
