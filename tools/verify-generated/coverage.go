package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path"
	"sort"
	"strings"
)

// parseCoverage keeps whole-file patterns, but treats registered document names
// literally, including names containing Git pathspec metacharacters.
func parseCoverage(whole, regions []byte) ([]string, []string, error) {
	fields := bytes.Split(whole, []byte{0})
	if len(fields) < 3 || len(fields)%2 != 1 || len(fields[len(fields)-1]) != 0 {
		return nil, nil, fmt.Errorf("empty or malformed whole-file output registry")
	}
	specs, producers := map[string]bool{}, map[string]bool{}
	for i := 0; i < len(fields)-1; i += 2 {
		producer, output := string(fields[i]), string(fields[i+1])
		if !strings.HasPrefix(producer, "generate-") || strings.ContainsAny(producer, " \t\r\n\x00/:") || len(producer) == len("generate-") {
			return nil, nil, fmt.Errorf("invalid whole-file producer %q", producer)
		}
		if err := validCoveragePath(output); err != nil {
			return nil, nil, err
		}
		producers[producer] = true
		specs[output] = true
	}
	var targets []string
	if err := json.Unmarshal(regions, &targets); err != nil {
		return nil, nil, fmt.Errorf("registry targets: %w", err)
	}
	if len(targets) == 0 {
		return nil, nil, fmt.Errorf("empty doc-region target registry")
	}
	for _, target := range targets {
		if err := validCoveragePath(target); err != nil {
			return nil, nil, err
		}
		specs[":(literal)"+target] = true
	}
	if len(specs) == 0 {
		return nil, nil, fmt.Errorf("empty derived generated coverage")
	}
	return sortedKeys(specs), sortedKeys(producers), nil
}
func validCoveragePath(p string) error {
	if p == "" || path.IsAbs(p) || p == "." || p != path.Clean(p) || p == ".." || strings.HasPrefix(p, "../") || strings.ContainsAny(p, "\x00\r\n") || strings.HasPrefix(p, ":") {
		return fmt.Errorf("invalid generated output path %q", p)
	}
	return nil
}
func sortedKeys(set map[string]bool) []string {
	result := make([]string, 0, len(set))
	for key := range set {
		result = append(result, key)
	}
	sort.Strings(result)
	return result
}
func makeExecutable() string {
	if command := os.Getenv("MAKE_FOR_SHELL"); command != "" {
		return command
	}
	return "make"
}
func coverageCommand(ctx context.Context, root string, argv ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...) //nolint:gosec // Executable and argv, never shell text; commands are build tooling selected by the caller.
	cmd.Dir = root
	cmd.Env = append(baseEnvironment(), "PWD="+root)
	var diagnostics bytes.Buffer
	cmd.Stderr = &diagnostics
	output, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("%s: %w: %s", argv[0], err, diagnostics.String())
	}
	return output, nil
}
func registeredCoverage(ctx context.Context, root, registryTool string) ([]string, error) {
	whole, err := coverageCommand(ctx, root, makeExecutable(), "--no-print-directory", "-s", "print-generated-whole-file-outputs")
	if err != nil {
		return nil, fmt.Errorf("whole-file output query: %w", err)
	}
	regions, err := coverageCommand(ctx, root, registryTool, "list-targets")
	if err != nil {
		return nil, fmt.Errorf("doc-region target query: %w", err)
	}
	specs, _, err := parseCoverage(whole, regions)
	return specs, err
}
