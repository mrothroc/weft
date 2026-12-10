package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"

	"wefthq.dev/weft/internal/testutil/e2ehost"
)

func main() {
	if err := dispatch(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func dispatch(args []string) error {
	if len(args) != 0 {
		switch args[0] {
		case "build-test-host":
			return buildTestHost(args[1:])
		case "run":
			return run(args[1:])
		}
	}
	return errors.New("usage: e2e-test run [flags] packages... | build-test-host [flags]")
}

func run(args []string) error {
	flags := flag.NewFlagSet("run", flag.ContinueOnError)
	timeout := flags.Duration("timeout", 0, "Go package test timeout (required)")
	count := flags.Int("count", 1, "uncached execution (must be 1)")
	processes := flags.Int("p", 1, "package serialization (must be 1)")
	parallel := flags.Int("parallel", 1, "test serialization (must be 1)")
	flags.Bool("race", false, "enable the race detector")
	flags.Bool("v", false, "verbose Go test output")
	flags.String("run", "", "run matching tests")
	flags.String("skip", "", "skip matching tests")
	var exclusions []string
	flags.Func("exclude-package", "exclude an exact selected import path (repeatable)", func(path string) error {
		exclusions = append(exclusions, path)
		return nil
	})
	profile := flags.String("coverprofile", "", "combined coverage profile")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if *timeout <= 0 || *count != 1 || *processes != 1 || *parallel != 1 || flags.NArg() == 0 {
		return errors.New("run requires a positive timeout, -count=1 -p=1 -parallel=1, and package selectors")
	}
	root, err := os.Getwd()
	if err != nil {
		return err
	}
	root, err = filepath.EvalSymlinks(root)
	if err != nil {
		return err
	}
	testFlags := []string{"-timeout=" + timeout.String(), "-count=1", "-p=1", "-parallel=1"}
	var buildFlags []string
	flags.Visit(func(f *flag.Flag) {
		switch f.Name {
		case "race", "v", "run", "skip":
			arg := "-" + f.Name + "=" + f.Value.String()
			testFlags = append(testFlags, arg)
			if f.Name == "race" {
				buildFlags = append(buildFlags, arg)
			}
		}
	})
	batches, err := listBatches(root, flags.Args(), buildFlags)
	if err != nil {
		return err
	}
	if len(exclusions) != 0 {
		batches, err = batches.excluding(exclusions)
		if err != nil {
			return err
		}
	}
	return runBatches(root, batches, testFlags, *profile)
}

type testBatches struct {
	other []string
	e2e   []string
}

func (b testBatches) excluding(paths []string) (testBatches, error) {
	for _, path := range paths {
		if !slices.Contains(b.other, path) && !slices.Contains(b.e2e, path) {
			return testBatches{}, fmt.Errorf("excluded package %q is not in the resolved selection", path)
		}
	}
	excluded := func(path string) bool { return slices.Contains(paths, path) }
	b.other = slices.DeleteFunc(b.other, excluded)
	b.e2e = slices.DeleteFunc(b.e2e, excluded)
	if len(b.other)+len(b.e2e) == 0 {
		return testBatches{}, errors.New("no selected Go packages remain after exclusions")
	}
	return b, nil
}

func listBatches(root string, patterns, buildFlags []string) (testBatches, error) {
	args := append([]string{"list", "-json"}, buildFlags...)
	cmd := exec.Command("go", append(args, patterns...)...)
	cmd.Dir = root
	cmd.Env = packageEnv("", false)
	cmd.Stderr = os.Stderr
	output, err := cmd.Output()
	if err != nil {
		return testBatches{}, fmt.Errorf("list selected Go packages: %w", err)
	}
	return decodeBatches(root, output)
}

func decodeBatches(root string, output []byte) (testBatches, error) {
	var batches testBatches
	decoder := json.NewDecoder(bytes.NewReader(output))
	for {
		var pkg struct{ Dir, ImportPath string }
		if err := decoder.Decode(&pkg); errors.Is(err, io.EOF) {
			break
		} else if err != nil {
			return testBatches{}, fmt.Errorf("read selected Go packages: %w", err)
		}
		if pkg.Dir == "" || pkg.ImportPath == "" {
			return testBatches{}, errors.New("selected package is missing a Go directory or import path")
		}
		if isE2EPackage(root, pkg.Dir) {
			batches.e2e = append(batches.e2e, pkg.ImportPath)
		} else {
			batches.other = append(batches.other, pkg.ImportPath)
		}
	}
	if len(batches.e2e)+len(batches.other) == 0 {
		return testBatches{}, errors.New("no Go packages matched the selection")
	}
	return batches, nil
}

func runBatches(root string, batches testBatches, flags []string, profile string) error {
	var scratch, manifest string
	if len(batches.e2e) != 0 || profile != "" {
		var err error
		scratch, err = os.MkdirTemp("", "weft-serial-test-")
		if err != nil {
			return err
		}
		defer func() { _ = os.RemoveAll(scratch) }()
	}
	if len(batches.e2e) != 0 {
		fmt.Println("BUILD shared E2E host: tagged Go build")
		var err error
		manifest, err = e2ehost.Build(root, scratch)
		if err != nil {
			return err
		}
	}
	var profiles []string
	var result error
	for _, batch := range []struct {
		name string
		pkgs []string
		e2e  bool
	}{
		{"app-plugin", batches.other, false},
		{"e2e", batches.e2e, true},
	} {
		if len(batch.pkgs) == 0 {
			continue
		}
		args := append([]string{"run", "./tools/cli-test-build-context", "--", "test"}, flags...)
		var batchProfile string
		if profile != "" {
			batchProfile = filepath.Join(scratch, batch.name+".out")
			args = append(args, "-coverprofile="+batchProfile)
		}
		cmd := exec.Command("go", append(args, batch.pkgs...)...)
		cmd.Dir = root
		cmd.Env = packageEnv(manifest, batch.e2e)
		cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
		runErr := cmd.Run()
		if runErr != nil {
			result = errors.Join(result, fmt.Errorf("%s Go tests: %w", batch.name, runErr))
		}
		if batchProfile != "" {
			if _, err := os.Stat(batchProfile); runErr != nil && errors.Is(err, os.ErrNotExist) {
				fmt.Printf("COVERAGE %s: unavailable after failed command\n", batch.name)
			} else {
				profiles = append(profiles, batchProfile)
			}
		}
	}
	if len(profiles) != 0 {
		result = errors.Join(result, mergeProfiles(profile, profiles))
	}
	return result
}
