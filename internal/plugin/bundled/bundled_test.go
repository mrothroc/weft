package bundled

import (
	"crypto/sha256"
	"encoding/hex"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"strconv"
	"strings"
	"testing"
)

const weftLocalRuntimeBinaryPath = "staged/weft-local/bin/weft-local"

func TestInventory_ListsWithoutStartingPlugin(t *testing.T) {
	entries, _, err := Inventory()
	if err != nil {
		t.Fatalf("Inventory() error = %v", err)
	}
	if len(entries) == 0 {
		t.Fatal("Inventory() returned no entries")
	}

	for _, entry := range entries {
		if strings.HasPrefix(entry.Path, "staged/weft-local/") {
			return
		}
	}
	t.Fatal("Inventory() has no entries rooted at staged/weft-local/")
}

func TestInventory_AggregateSizeUnderCap(t *testing.T) {
	_, aggregate, err := Inventory()
	if err != nil {
		t.Fatalf("Inventory() error = %v", err)
	}
	if aggregate > MaxAggregateBytes {
		t.Fatalf("aggregate size %d exceeds cap %d", aggregate, MaxAggregateBytes)
	}
}

func TestInventory_BinaryPathNonEmpty(t *testing.T) {
	entries, _, err := Inventory()
	if err != nil {
		t.Fatalf("Inventory() error = %v", err)
	}

	for _, entry := range entries {
		if strings.HasPrefix(entry.Path, "staged/weft-local/bin/") && entry.Path != "" && entry.SizeBytes > 0 {
			return
		}
	}
	t.Fatal("Inventory() has no non-empty entry under staged/weft-local/bin/")
}

// TestInventory_ContainsSDLCLifecycleWorkflows guards a regression
// where the bundled package staged only default.yaml + simple-pipeline.yaml,
// not the canonical SDLC lifecycle workflows. Once the in-process plugin boot
// path was removed, host-side workflow resolution (e.g. `weft init`
// reading "software-engineering") reads exclusively from the materialized
// bundled cache. If these are dropped from the staged tree again, a clean
// (no `make install`) `weft init` breaks. Keep them staged.
func TestInventory_ContainsSDLCLifecycleWorkflows(t *testing.T) {
	entries, _, err := Inventory()
	if err != nil {
		t.Fatalf("Inventory() error = %v", err)
	}

	required := []string{
		"staged/weft-local/workflows/software-engineering.yaml",
		"staged/weft-local/workflows/design-lifecycle.yaml",
		"staged/weft-local/workflows/release-lifecycle.yaml",
		"staged/weft-local/workflows/escalation-lifecycle.yaml",
	}
	have := make(map[string]bool, len(entries))
	for _, entry := range entries {
		have[entry.Path] = true
	}
	for _, want := range required {
		if !have[want] {
			t.Errorf("bundled package is missing required SDLC lifecycle workflow %q; "+
				"host-side workflow resolution (weft init) will fail on a clean install. "+
				"Run 'make stage-bundled-package' after confirming stage-bundled-package "+
				"stages sdlc-contract/workflows.", want)
		}
	}
}

func TestFS_ContainsExpectedAssetCategories(t *testing.T) {
	found := map[string]bool{
		"manifest":  false,
		"workflows": false,
		"docs":      false,
		"schemas":   false,
		"skills":    false,
		"bin":       false,
	}

	err := fs.WalkDir(FS, "staged", func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		switch {
		case path == "staged/weft-local/plugin.yaml":
			found["manifest"] = true
		case strings.HasPrefix(path, "staged/weft-local/workflows/"):
			found["workflows"] = true
		case strings.HasPrefix(path, "staged/weft-local/docs/"):
			found["docs"] = true
		case strings.HasPrefix(path, "staged/weft-local/schemas/"):
			found["schemas"] = true
		case strings.HasPrefix(path, "staged/weft-local/skills/"):
			found["skills"] = true
		case strings.HasPrefix(path, "staged/weft-local/bin/"):
			found["bin"] = true
		}
		return nil
	})
	if err != nil {
		t.Fatalf("WalkDir(staged) error = %v", err)
	}

	for name, ok := range found {
		if !ok {
			t.Fatalf("missing staged asset category %q", name)
		}
	}
}

func TestInventory_MatchesEmbedFS(t *testing.T) {
	entries, recordedAggregate, err := Inventory()
	if err != nil {
		t.Fatalf("Inventory() error = %v", err)
	}

	byPath := make(map[string]Entry, len(entries))
	for _, entry := range entries {
		if entry.Path == "" {
			t.Fatal("inventory contains an empty path")
		}
		if _, exists := byPath[entry.Path]; exists {
			t.Fatalf("inventory contains duplicate path %q", entry.Path)
		}
		byPath[entry.Path] = entry
	}

	seen := make(map[string]bool, len(entries))
	var aggregate int64
	err = fs.WalkDir(FS, "staged", func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		if path == weftLocalRuntimeBinaryPath {
			// The real bundled stdio binary is a same-platform build artifact
			// generated into the embed tree before host builds. inventory.json
			// tracks only committed, platform-neutral content, so the runtime
			// binary is intentionally exempt here; the .placeholder still must
			// match inventory like every other committed file.
			return nil
		}

		entry, ok := byPath[path]
		if !ok {
			t.Fatalf("staged file %q is missing from inventory", path)
		}

		data, err := FS.ReadFile(path)
		if err != nil {
			t.Fatalf("ReadFile(%q) error = %v", path, err)
		}
		size := int64(len(data))
		if entry.SizeBytes != size {
			t.Fatalf("inventory size for %q = %d, want %d", path, entry.SizeBytes, size)
		}

		sum := sha256.Sum256(data)
		actualSHA := hex.EncodeToString(sum[:])
		if entry.SHA256 != actualSHA {
			t.Fatalf("inventory sha256 for %q = %s, want %s", path, entry.SHA256, actualSHA)
		}

		seen[path] = true
		aggregate += size
		return nil
	})
	if err != nil {
		t.Fatalf("WalkDir(staged) error = %v", err)
	}

	if len(seen) != len(byPath) {
		for path := range byPath {
			if !seen[path] {
				t.Fatalf("inventory entry %q has no staged file", path)
			}
		}
	}
	if recordedAggregate != aggregate {
		t.Fatalf("recorded aggregate = %d, want %d", recordedAggregate, aggregate)
	}
}

func TestBundledPackageHasNoPluginImports(t *testing.T) {
	// Discover every non-test .go file in the package dynamically so a new
	// production file in this package cannot bypass the host-import-purity
	// guard by being added without updating a hand-maintained list.
	dirEntries, err := os.ReadDir(".")
	if err != nil {
		t.Fatalf("ReadDir(.) error = %v", err)
	}
	var goFiles []string
	for _, ent := range dirEntries {
		if ent.IsDir() {
			continue
		}
		name := ent.Name()
		if !strings.HasSuffix(name, ".go") {
			continue
		}
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		goFiles = append(goFiles, name)
	}
	if len(goFiles) == 0 {
		t.Fatal("no non-test .go files discovered in internal/plugin/bundled (test would silently pass)")
	}

	for _, filename := range goFiles {
		raw, err := os.ReadFile(filename)
		if err != nil {
			t.Fatalf("ReadFile(%q) error = %v", filename, err)
		}

		parsed, err := parser.ParseFile(token.NewFileSet(), filename, raw, parser.ImportsOnly)
		if err != nil {
			t.Fatalf("ParseFile(%q) error = %v", filename, err)
		}

		for _, spec := range parsed.Imports {
			importPath, err := strconv.Unquote(spec.Path.Value)
			if err != nil {
				t.Fatalf("Unquote(%q) error = %v", spec.Path.Value, err)
			}
			if strings.HasPrefix(importPath, "wefthq.dev/weft/plugins") {
				t.Fatalf("%s imports plugin implementation path %q", filename, importPath)
			}
		}
	}
}
