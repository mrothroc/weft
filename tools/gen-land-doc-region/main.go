// Command gen-land-doc-region renders the coordinator's outcome and reason references.
package main

import (
	"fmt"
	"os"

	"wefthq.dev/weft/internal/landqueue"
)

func main() {
	if len(os.Args) != 2 {
		fmt.Fprintln(os.Stderr, "usage: gen-land-doc-region <land-exit-status|land-reasons>")
		os.Exit(2)
	}
	if err := landqueue.WriteReference(os.Stdout, os.Args[1]); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
