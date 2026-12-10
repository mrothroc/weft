package main

import (
	"bytes"
	"flag"
	"fmt"
	"os"

	"wefthq.dev/weft/sdlc-contract/toolvocab"
)

func main() {
	out := flag.String("out", "toolvocab/vocabulary.json", "output file")
	check := flag.Bool("check", false, "check the output without writing")
	flag.Parse()
	if err := run(*out, *check); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(path string, check bool) error {
	data, err := toolvocab.VocabularyJSON()
	if err != nil {
		return err
	}
	if check {
		current, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if !bytes.Equal(current, data) {
			return fmt.Errorf("%s: generated vocabulary is stale", path)
		}
		return nil
	}
	return os.WriteFile(path, data, 0o644)
}
