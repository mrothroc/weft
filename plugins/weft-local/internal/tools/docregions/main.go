// Command docregions runs the registry for make generate and CI, which must
// not depend on a built host binary.
package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"sort"

	"wefthq.dev/weft/plugins/weft-local/internal/docregions"
)

const usage = "usage: docregions <sync|verify|list-targets> [--paranoid] [--build-go-generators] (from repository root)"

func main() {
	root, err := os.Getwd()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	os.Exit(run(os.Args[1:], root, os.Stdout, os.Stderr))
}

// parseArgs accepts exactly one verb and the flags that verb supports. sync
// refuses --paranoid: it writes, and a double-run on a writing path would
// change what sync means without changing what it guarantees.
func parseArgs(args []string) (string, docregions.Options, error) {
	var verb string
	var opts docregions.Options
	for _, arg := range args {
		switch arg {
		case "sync", "verify", "list-targets":
			if verb != "" {
				return "", opts, fmt.Errorf("%s", usage)
			}
			verb = arg
		case "--paranoid":
			if opts.Paranoid {
				return "", opts, fmt.Errorf("%s", usage)
			}
			opts.Paranoid = true
		case "--build-go-generators":
			if opts.BuildGoGenerators {
				return "", opts, fmt.Errorf("%s", usage)
			}
			opts.BuildGoGenerators = true
		default:
			return "", opts, fmt.Errorf("%s", usage)
		}
	}
	if verb == "" || (verb == "sync" && opts.Paranoid) || (verb == "list-targets" && (opts.Paranoid || opts.BuildGoGenerators)) {
		return "", opts, fmt.Errorf("%s", usage)
	}
	return verb, opts, nil
}

// run is the testable entrypoint: it never calls os.Exit and resolves no
// process state, so the flag-to-Options path can be asserted directly.
func run(args []string, root string, stdout, stderr io.Writer) int {
	verb, opts, err := parseArgs(args)
	if err != nil {
		_, _ = fmt.Fprintln(stderr, err)
		return 2
	}
	if verb == "list-targets" {
		inputs, err := docregions.RegistryInputs(root)
		if err != nil {
			_, _ = fmt.Fprintln(stderr, err)
			return 2
		}
		if len(inputs) == 0 {
			_, _ = fmt.Fprintln(stderr, "empty_generator_registry: no registered targets")
			return 2
		}
		unique := map[string]bool{}
		for _, input := range inputs {
			unique[input.Target] = true
		}
		targets := make([]string, 0, len(unique))
		for target := range unique {
			targets = append(targets, target)
		}
		sort.Strings(targets)
		if err := json.NewEncoder(stdout).Encode(targets); err != nil {
			_, _ = fmt.Fprintln(stderr, err)
			return 2
		}
		return 0
	}
	var report docregions.Report
	if verb == "sync" {
		report = docregions.Sync(context.Background(), root, opts)
	} else {
		report = docregions.Verify(context.Background(), root, opts)
	}
	if err := json.NewEncoder(stdout).Encode(report); err != nil {
		_, _ = fmt.Fprintln(stderr, err)
		return 2
	}
	return report.ExitCode
}
