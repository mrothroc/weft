package logtail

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
// would collapse away before the tailer's registry could inventory them.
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

// TestNewWithInputsCarriesRawRuntimeSpelling proves the log tailer builds its
// registry from the raw invocation spelling and carries that spelling into the
// generated inventory, so a secret in the operator-typed alias stays redacted.
func TestNewWithInputsCarriesRawRuntimeSpelling(t *testing.T) {
	for i, c := range newRawRuntimeSpellingCases(t) {
		t.Run(fmt.Sprintf("case-%d", i), func(t *testing.T) {
			inputs := runtimepath.Inputs{Home: t.TempDir(), RuntimeDir: c.raw}
			previous := newRuntimeRegistry
			var captured *runtimeregistry.Registry
			newRuntimeRegistry = func(in runtimepath.Inputs) (*runtimeregistry.Registry, error) {
				reg, err := runtimeregistry.NewWithInputs(in)
				captured = reg
				return reg, err
			}
			t.Cleanup(func() { newRuntimeRegistry = previous })
			tailer, err := NewWithInputs(inputs)
			if err != nil || tailer == nil {
				t.Fatalf("NewWithInputs: %v", err)
			}
			if captured == nil {
				t.Fatal("NewWithInputs did not build a registry")
			}
			if !slices.Contains(captured.GeneratedPaths("worker-id"), c.raw) {
				t.Fatalf("raw runtime spelling %q absent from %q", c.raw, captured.GeneratedPaths("worker-id"))
			}
		})
	}
}
