package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"wefthq.dev/weft/internal/testutil/e2ehost"
)

func isE2EPackage(root, dir string) bool {
	if dir == "" {
		return false
	}
	// go list reports Dir through the inherited logical PWD, while root is
	// resolved physically (/var and /private/var on Darwin); compare both
	// sides physically, and in the same form when either cannot be resolved.
	physicalRoot, rootErr := filepath.EvalSymlinks(root)
	physicalDir, dirErr := filepath.EvalSymlinks(dir)
	if rootErr == nil && dirErr == nil {
		root, dir = physicalRoot, physicalDir
	}
	rel, err := filepath.Rel(filepath.Join(root, "test", "e2e"), dir)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel)
}

func packageEnv(manifest string, e2e bool) []string {
	env := []string{}
	for _, value := range os.Environ() {
		if !strings.HasPrefix(value, e2ehost.Env+"=") {
			env = append(env, value)
		}
	}
	if e2e && manifest != "" {
		env = append(env, e2ehost.Env+"="+manifest)
	}
	return env
}

func buildTestHost(args []string) error {
	flags := flag.NewFlagSet("build-test-host", flag.ContinueOnError)
	root := flags.String("root", ".", "host source checkout")
	output := flags.String("output", "", "private executable path")
	development := flags.Bool("development-make", false, "build weft using the checkout's Make recipe")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() != 0 || *development == (*output != "") {
		return fmt.Errorf("build-test-host requires exactly one of -output or -development-make")
	}
	absRoot, err := filepath.Abs(*root)
	if err != nil {
		return err
	}
	if *development {
		return e2ehost.BuildDevelopment(context.Background(), absRoot, nil)
	}
	absOutput, err := filepath.Abs(*output)
	if err != nil {
		return err
	}
	return e2ehost.BuildBinary(context.Background(), absRoot, absOutput, nil)
}
