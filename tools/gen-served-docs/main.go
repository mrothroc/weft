// Command gen-served-docs regenerates embedded served-doc copies from their
// canonical docs/ source so the two cannot drift.
package main

import (
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"

	"wefthq.dev/weft/internal/serveddocs"
	"wefthq.dev/weft/internal/storepaths"
)

func main() {
	src := flag.String("src", "", "canonical source document")
	out := flag.String("out", "", "generated served document")
	flag.Parse()

	if *src == "" {
		fmt.Fprintln(os.Stderr, "gen-served-docs: -src is required")
		os.Exit(1)
	}
	if *out == "" {
		fmt.Fprintln(os.Stderr, "gen-served-docs: -out is required")
		os.Exit(1)
	}

	// Normalize the generator flags; the output owner separately checks the
	// destination before opening it.
	srcPath := filepath.Clean(*src)
	outPath := filepath.Clean(*out)

	data, err := os.ReadFile(srcPath) // #nosec G304 -- build-time generator, srcPath is a fixed go:generate argument
	if err != nil {
		fmt.Fprintf(os.Stderr, "gen-served-docs: read %q: %v\n", srcPath, err)
		os.Exit(1)
	}
	rendered, err := serveddocs.Render(data, srcPath, outPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "gen-served-docs: render %q: %v\n", srcPath, err)
		os.Exit(1)
	}
	if err := writeServedOutput(outPath, rendered, 0o644); err != nil {
		fmt.Fprintf(os.Stderr, "gen-served-docs: write %q: %v\n", outPath, err)
		os.Exit(1)
	}
}

func writeServedOutput(path string, data []byte, mode os.FileMode) (result error) {
	checked, err := storepaths.RefuseProtectedDestination(path, nil, nil)
	if err != nil {
		return err
	}
	defer func() { result = errors.Join(result, checked.Close()) }()

	flags := os.O_RDWR
	if checked.Fresh() {
		flags |= os.O_CREATE | os.O_EXCL
	}
	file, err := checked.Root.OpenFile(checked.Name, flags, mode)
	if err != nil {
		return err
	}
	defer func() { result = errors.Join(result, file.Close()) }()
	if err = checked.VerifyFile(file); err != nil {
		return err
	}
	if err = file.Truncate(0); err != nil {
		return err
	}
	_, err = file.Write(data)
	return err
}
