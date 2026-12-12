package mcp

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"wefthq.dev/weft/internal/worker/runtimepath"
	"wefthq.dev/weft/internal/worker/runtimeregistry"
)

// rawRuntimeSpellingCase is one operator-typed runtime-dir spelling. The
// symlinked parent and the "/./" segment are exactly the aliases a canonicalizer
// would collapse away before the registry could inventory them.
type rawRuntimeSpellingCase struct {
	raw    string
	secret string
}

func newRawRuntimeSpellingCases(t *testing.T) []rawRuntimeSpellingCase {
	t.Helper()
	parent := t.TempDir()

	symlinkSecret := "symlinked-runtime-spelling"
	physicalA := filepath.Join(parent, "physical-a")
	if err := os.Mkdir(physicalA, 0o700); err != nil {
		t.Fatal(err)
	}
	linkA := filepath.Join(parent, symlinkSecret)
	if err := os.Symlink(physicalA, linkA); err != nil {
		t.Fatal(err)
	}
	rawA := filepath.Join(linkA, "pool-raw")
	if err := os.Mkdir(rawA, 0o700); err != nil {
		t.Fatal(err)
	}

	physicalB := filepath.Join(parent, "physical-b")
	if err := os.Mkdir(physicalB, 0o700); err != nil {
		t.Fatal(err)
	}
	linkB := filepath.Join(parent, "link")
	if err := os.Symlink(physicalB, linkB); err != nil {
		t.Fatal(err)
	}
	rawB := linkB + string(filepath.Separator) + "." + string(filepath.Separator) + "pool-uncleaned-secret"
	if err := os.Mkdir(rawB, 0o700); err != nil {
		t.Fatal(err)
	}

	return []rawRuntimeSpellingCase{
		{raw: rawA, secret: symlinkSecret},
		{raw: rawB, secret: "." + string(filepath.Separator) + "pool-uncleaned-secret"},
	}
}

// captureWorkerToolRegistry routes newWorkerToolRuntimeRegistry through a
// recording wrapper for the duration of the test.
func captureWorkerToolRegistry(t *testing.T) **runtimeregistry.Registry {
	t.Helper()
	previous := newWorkerToolRuntimeRegistry
	var captured *runtimeregistry.Registry
	newWorkerToolRuntimeRegistry = func(inputs runtimepath.Inputs) (*runtimeregistry.Registry, error) {
		reg, err := runtimeregistry.NewWithInputs(inputs)
		captured = reg
		return reg, err
	}
	t.Cleanup(func() { newWorkerToolRuntimeRegistry = previous })
	return &captured
}

// TestWorkerToolEntryPointCarriesRawRuntimeSpelling proves both worker-tool
// constructors build their roster registry from the raw invocation spelling and
// carry that spelling into the generated inventory. The log-tailer half of the
// constructor is exercised here and its raw registry is pinned by logtail's own
// TestNewWithInputsCarriesRawRuntimeSpelling.
func TestWorkerToolEntryPointCarriesRawRuntimeSpelling(t *testing.T) {
	for i, c := range newRawRuntimeSpellingCases(t) {
		t.Run(fmt.Sprintf("case-%d", i), func(t *testing.T) {
			inputs := runtimepath.Inputs{Home: t.TempDir(), RuntimeDir: c.raw}

			captured := captureWorkerToolRegistry(t)
			tool := newWorkerTool(inputs)
			if _, err := tool.entries(); err != nil {
				t.Fatalf("newWorkerTool entries: %v", err)
			}
			if *captured == nil {
				t.Fatal("newWorkerTool did not build a registry")
			}
			if !slices.Contains((*captured).GeneratedPaths("worker-id"), c.raw) {
				t.Fatalf("newWorkerTool raw runtime spelling %q absent from %q", c.raw, (*captured).GeneratedPaths("worker-id"))
			}
			tailer, err := tool.newTailer()
			if err != nil || tailer == nil {
				t.Fatalf("newWorkerTool tailer: %v", err)
			}

			capturedDeps := captureWorkerToolRegistry(t)
			depsTool := NewWorkerToolWithDeps(nil, DaemonToolDeps{RuntimeInputs: inputs}, nil)
			if _, err := depsTool.entries(); err != nil {
				t.Fatalf("NewWorkerToolWithDeps entries: %v", err)
			}
			if *capturedDeps == nil {
				t.Fatal("NewWorkerToolWithDeps did not build a registry")
			}
			if !slices.Contains((*capturedDeps).GeneratedPaths("worker-id"), c.raw) {
				t.Fatalf("NewWorkerToolWithDeps raw runtime spelling %q absent from %q", c.raw, (*capturedDeps).GeneratedPaths("worker-id"))
			}
		})
	}
}
