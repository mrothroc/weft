package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// writeFile is a small helper. The inventory tool walks any subtree as
// long as it contains *.go files, so tests assemble repo-root-shaped
// trees and point inventory() at them with the temp dir as root.
func writeFile(t *testing.T, root, rel, contents string) {
	t.Helper()
	full := filepath.Join(root, rel)
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", filepath.Dir(full), err)
	}
	if err := os.WriteFile(full, []byte(contents), 0o644); err != nil {
		t.Fatalf("write %s: %v", full, err)
	}
}

func TestClassify_Buckets(t *testing.T) {
	cases := map[string]string{
		"wefthq.dev/weft/plugins/weft-local/workflows":             "direct_plugin_imports",
		"wefthq.dev/weft/plugins/weft-sdlc":                        "direct_plugin_imports",
		"wefthq.dev/weft/internal/model":                           "domain_imports",
		"wefthq.dev/weft/internal/model/sub":                       "domain_imports",
		"wefthq.dev/weft/internal/service":                         "domain_imports",
		"wefthq.dev/weft/plugins/weft-local/storage/pluginadapter": "domain_imports",
		"wefthq.dev/weft/internal/review":                          "domain_imports",
		"wefthq.dev/weft/sdlc-contract":                            "domain_imports",
		"wefthq.dev/weft/sdlc-contract/sub":                        "domain_imports",
		// Neutral imports must be ignored entirely.
		"wefthq.dev/weft/core":            "",
		"wefthq.dev/weft/internal/daemon": "",
		"fmt":                             "",
		// Prefix-but-not-package match must NOT classify as domain.
		// internal/modeling is not internal/model.
		"wefthq.dev/weft/internal/modeling": "",
	}
	for path, want := range cases {
		t.Run(path, func(t *testing.T) {
			if got := classify(path); got != want {
				t.Errorf("classify(%q) = %q, want %q", path, got, want)
			}
		})
	}
}

func TestInventory_ProductionFile_PluginAndDomainImports(t *testing.T) {
	root := t.TempDir()
	writeFile(t, root, "internal/cli/cmd.go", `package cli

import (
	_ "wefthq.dev/weft/internal/model"
	_ "wefthq.dev/weft/plugins/weft-local/workflows"
)
`)
	rep, err := inventory(root, []string{"internal/cli"})
	if err != nil {
		t.Fatalf("inventory: %v", err)
	}
	if len(rep.DirectPluginImports) != 1 {
		t.Fatalf("direct plugin: want 1 entry, got %d: %+v", len(rep.DirectPluginImports), rep.DirectPluginImports)
	}
	if len(rep.DomainImports) != 1 {
		t.Fatalf("domain: want 1 entry, got %d: %+v", len(rep.DomainImports), rep.DomainImports)
	}
	if rep.DirectPluginImports[0].ImportPath != "wefthq.dev/weft/plugins/weft-local/workflows" {
		t.Errorf("plugin path = %q", rep.DirectPluginImports[0].ImportPath)
	}
	if rep.DomainImports[0].ImportPath != "wefthq.dev/weft/internal/model" {
		t.Errorf("domain path = %q", rep.DomainImports[0].ImportPath)
	}
	if rep.DirectPluginImports[0].ImporterDir != "internal/cli" {
		t.Errorf("importer dir = %q, want internal/cli", rep.DirectPluginImports[0].ImporterDir)
	}
}

func TestInventory_TestFiles_AreExcluded(t *testing.T) {
	root := t.TempDir()
	writeFile(t, root, "internal/service/handler_test.go", `package service

import _ "wefthq.dev/weft/plugins/weft-local/workflows"
`)
	rep, err := inventory(root, []string{"internal/service"})
	if err != nil {
		t.Fatalf("inventory: %v", err)
	}
	if len(rep.DirectPluginImports) != 0 || len(rep.DomainImports) != 0 {
		t.Fatalf("test file imports must be excluded; got %+v / %+v", rep.DirectPluginImports, rep.DomainImports)
	}
}

func TestInventory_AllowMarkerRecorded(t *testing.T) {
	root := t.TempDir()
	writeFile(t, root, "internal/service/wired.go", `package service

import (
	_ "wefthq.dev/weft/internal/model" // purity-allow:legacy-bridge-removed
)
`)
	rep, err := inventory(root, []string{"internal/service"})
	if err != nil {
		t.Fatalf("inventory: %v", err)
	}
	if len(rep.DomainImports) != 1 {
		t.Fatalf("want 1 domain entry, got %d", len(rep.DomainImports))
	}
	e := rep.DomainImports[0]
	if !e.HasAllow {
		t.Errorf("HasAllow = false, want true")
	}
	if e.AllowReason != "legacy-bridge-removed" {
		t.Errorf("AllowReason = %q, want legacy-bridge-removed", e.AllowReason)
	}
}

func TestInventory_CategoryLevelAllowMarker_AppliesFileWide(t *testing.T) {
	root := t.TempDir()
	// File-wide category marker on the package-doc-comment block.
	// EVERY plugin import in this file should be marked exempt and
	// carry the category reason, matching lint-core-purity's
	// hasCategoryAllow semantics.
	writeFile(t, root, "internal/cli/wired.go", `// Package cli is the host CLI.
//
// purity-allow:plugin-import:legacy-embedded-registration
package cli

import (
	_ "wefthq.dev/weft/plugins/weft-local/workflows"
	_ "wefthq.dev/weft/plugins/weft-local/review"
)
`)
	rep, err := inventory(root, []string{"internal/cli"})
	if err != nil {
		t.Fatalf("inventory: %v", err)
	}
	if len(rep.DirectPluginImports) != 2 {
		t.Fatalf("want 2 plugin entries, got %d", len(rep.DirectPluginImports))
	}
	for _, e := range rep.DirectPluginImports {
		if !e.HasAllow {
			t.Errorf("entry %+v: HasAllow = false, want true", e)
		}
		if e.AllowReason != "legacy-embedded-registration" {
			t.Errorf("entry %+v: AllowReason = %q, want legacy-embedded-registration", e, e.AllowReason)
		}
	}
}

func TestInventory_CategoryMarker_DoesNotBleedToWrongBucket(t *testing.T) {
	// A plugin-import category marker must NOT exempt domain imports
	// in the same file. The lint guard scopes category markers by
	// category; the inventory must do the same.
	root := t.TempDir()
	writeFile(t, root, "internal/cli/mixed.go", `// purity-allow:plugin-import:plugin-only-exemption
package cli

import (
	_ "wefthq.dev/weft/plugins/weft-local/workflows"
	_ "wefthq.dev/weft/internal/model"
)
`)
	rep, err := inventory(root, []string{"internal/cli"})
	if err != nil {
		t.Fatalf("inventory: %v", err)
	}
	if len(rep.DirectPluginImports) != 1 || !rep.DirectPluginImports[0].HasAllow {
		t.Errorf("plugin import should be exempted: %+v", rep.DirectPluginImports)
	}
	if len(rep.DomainImports) != 1 || rep.DomainImports[0].HasAllow {
		t.Errorf("domain import must NOT be exempted by plugin-import category: %+v", rep.DomainImports)
	}
}

func TestInventory_LineAndCategoryMarkers_Coexist(t *testing.T) {
	// A line-level marker on a domain import should still attach to
	// that specific line even when a file-wide plugin-import
	// category marker exists. The two systems must not interfere.
	root := t.TempDir()
	writeFile(t, root, "internal/cli/coexist.go", `// purity-allow:plugin-import:plugin-exempt
package cli

import (
	_ "wefthq.dev/weft/plugins/weft-local/workflows"
	_ "wefthq.dev/weft/internal/model" // purity-allow:line-level-reason
)
`)
	rep, err := inventory(root, []string{"internal/cli"})
	if err != nil {
		t.Fatalf("inventory: %v", err)
	}
	if len(rep.DirectPluginImports) != 1 || rep.DirectPluginImports[0].AllowReason != "plugin-exempt" {
		t.Errorf("plugin reason = %q, want plugin-exempt: %+v", rep.DirectPluginImports[0].AllowReason, rep.DirectPluginImports)
	}
	if len(rep.DomainImports) != 1 || rep.DomainImports[0].AllowReason != "line-level-reason" {
		t.Errorf("domain reason = %q, want line-level-reason: %+v", rep.DomainImports[0].AllowReason, rep.DomainImports)
	}
}

func TestClassify_RootPluginsPackage(t *testing.T) {
	// The bare plugins root path must classify as a plugin import.
	if got := classify("wefthq.dev/weft/plugins"); got != "direct_plugin_imports" {
		t.Errorf("classify(root) = %q, want direct_plugin_imports", got)
	}
}

func TestInventory_NeutralImports_NotReported(t *testing.T) {
	root := t.TempDir()
	writeFile(t, root, "internal/daemon/loop.go", `package daemon

import (
	"fmt"
	_ "wefthq.dev/weft/core"
)

var _ = fmt.Sprintf
`)
	rep, err := inventory(root, []string{"internal/daemon"})
	if err != nil {
		t.Fatalf("inventory: %v", err)
	}
	if len(rep.DirectPluginImports) != 0 || len(rep.DomainImports) != 0 {
		t.Fatalf("neutral imports should not be reported; got %+v / %+v", rep.DirectPluginImports, rep.DomainImports)
	}
}

func TestInventory_OutputIsDeterministicallySorted(t *testing.T) {
	root := t.TempDir()
	// Deliberately write files in non-sorted order and with multiple
	// imports per file, on multiple lines, to exercise every layer
	// of the sort key cascade.
	writeFile(t, root, "internal/service/z.go", `package service

import (
	_ "wefthq.dev/weft/plugins/weft-local/storage"
	_ "wefthq.dev/weft/internal/model"
)
`)
	writeFile(t, root, "internal/cli/a.go", `package cli

import (
	_ "wefthq.dev/weft/plugins/weft-local/workflows"
)
`)
	writeFile(t, root, "internal/cli/b.go", `package cli

import _ "wefthq.dev/weft/internal/review"
`)

	dirs := []string{"internal/service", "internal/cli"}

	first, err := inventory(root, dirs)
	if err != nil {
		t.Fatalf("inventory pass 1: %v", err)
	}
	second, err := inventory(root, dirs)
	if err != nil {
		t.Fatalf("inventory pass 2: %v", err)
	}
	// Reflect deepEqual is the strongest determinism assertion we
	// can make on the struct itself. The byte-level check below
	// pins the serialized form too, since downstream tools diff
	// the JSON.
	if !reflect.DeepEqual(first, second) {
		t.Fatalf("inventory output not deterministic across runs:\nfirst:  %+v\nsecond: %+v", first, second)
	}
	b1, _ := json.MarshalIndent(first, "", "  ")
	b2, _ := json.MarshalIndent(second, "", "  ")
	if !bytes.Equal(b1, b2) {
		t.Fatalf("JSON encoding not deterministic:\nfirst:\n%s\nsecond:\n%s", b1, b2)
	}

	// And the in-bucket ordering must be ascending on
	// (importer_dir, file, line, import_path).
	assertSorted := func(name string, es []entry) {
		t.Helper()
		for i := 1; i < len(es); i++ {
			a, b := es[i-1], es[i]
			if !lessEntry(a, b) {
				t.Errorf("%s not sorted at index %d: %+v >= %+v", name, i, a, b)
			}
		}
	}
	assertSorted("direct_plugin_imports", first.DirectPluginImports)
	assertSorted("domain_imports", first.DomainImports)
}

func lessEntry(a, b entry) bool {
	if a.ImporterDir != b.ImporterDir {
		return a.ImporterDir < b.ImporterDir
	}
	if a.File != b.File {
		return a.File < b.File
	}
	if a.Line != b.Line {
		return a.Line < b.Line
	}
	return a.ImportPath < b.ImportPath
}

func TestInventory_PluginPrefixWins_PluginReExportsDomain(t *testing.T) {
	// If a future plugin re-exports an internal domain package, the
	// importing file should land in direct_plugin_imports — the
	// migration target is "route through the plugin contract", which
	// classifies on the import path the host file wrote, not on what
	// the plugin happens to re-export. classify() encodes this.
	if got := classify("wefthq.dev/weft/plugins/weft-local/internal/model"); got != "direct_plugin_imports" {
		t.Errorf("plugin re-export = %q, want direct_plugin_imports", got)
	}
}

func TestInventory_MissingDirectoryDoesNotError(t *testing.T) {
	root := t.TempDir()
	rep, err := inventory(root, []string{"internal/does-not-exist"})
	if err != nil {
		t.Fatalf("inventory: %v", err)
	}
	if len(rep.DirectPluginImports) != 0 || len(rep.DomainImports) != 0 {
		t.Fatalf("missing dir should yield empty inventory; got %+v / %+v", rep.DirectPluginImports, rep.DomainImports)
	}
}

func TestInventory_SummaryCounts(t *testing.T) {
	root := t.TempDir()
	writeFile(t, root, "internal/cli/a.go", `package cli

import (
	_ "wefthq.dev/weft/internal/model"
	_ "wefthq.dev/weft/internal/model"
	_ "wefthq.dev/weft/plugins/weft-local/workflows"
)
`)
	rep, err := inventory(root, []string{"internal/cli"})
	if err != nil {
		t.Fatalf("inventory: %v", err)
	}
	s := buildSummary(rep)
	if s.DirectPluginCount != 1 {
		t.Errorf("direct plugin count = %d, want 1", s.DirectPluginCount)
	}
	if s.DomainCount != 2 {
		t.Errorf("domain count = %d, want 2", s.DomainCount)
	}
	if s.PerImportPathCounts["wefthq.dev/weft/internal/model"] != 2 {
		t.Errorf("per-import-path count for internal/model = %d, want 2", s.PerImportPathCounts["wefthq.dev/weft/internal/model"])
	}
	if s.PerImporterDirCounts["internal/cli"] != 3 {
		t.Errorf("per-importer-dir count for internal/cli = %d, want 3", s.PerImporterDirCounts["internal/cli"])
	}
}

// TestInventory_RealRepo runs the inventory against the real
// repository and asserts the output parses and is deterministic across
// two invocations. This is the regression guard for "snapshot diff is
// reviewable": if any future change to the tool reintroduces map-order
// nondeterminism, this test will be flaky.
func TestInventory_RealRepo_Deterministic(t *testing.T) {
	root := repoRoot(t)
	dirs := defaultDirs

	first, err := inventory(root, dirs)
	if err != nil {
		t.Fatalf("real inventory pass 1: %v", err)
	}
	second, err := inventory(root, dirs)
	if err != nil {
		t.Fatalf("real inventory pass 2: %v", err)
	}
	b1, err := json.MarshalIndent(first, "", "  ")
	if err != nil {
		t.Fatalf("marshal first: %v", err)
	}
	b2, err := json.MarshalIndent(second, "", "  ")
	if err != nil {
		t.Fatalf("marshal second: %v", err)
	}
	if !bytes.Equal(b1, b2) {
		t.Fatalf("real-repo inventory not deterministic across runs (diff omitted; rerun locally to inspect)")
	}
	// Sanity: every entry's importer_dir must be one of the requested
	// directories or a descendant — guards against the walker
	// accidentally drifting into siblings.
	for _, e := range append(append([]entry{}, first.DirectPluginImports...), first.DomainImports...) {
		ok := false
		for _, d := range dirs {
			if e.ImporterDir == d || strings.HasPrefix(e.ImporterDir, d+"/") {
				ok = true
				break
			}
		}
		if !ok {
			t.Errorf("entry importer_dir %q is outside the requested dirs %v: %+v", e.ImporterDir, dirs, e)
		}
	}
}

func repoRoot(t *testing.T) string {
	t.Helper()
	wd, err := os.Getwd()
	if err != nil {
		t.Fatalf("getwd: %v", err)
	}
	dir := wd
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatalf("no go.mod found from %s", wd)
		}
		dir = parent
	}
}
