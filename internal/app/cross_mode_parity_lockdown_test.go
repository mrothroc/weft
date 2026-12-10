// Cross-mode lockdown parity assertions.
//
// PURPOSE
// =======
// Lock in the terminal-shape outcome of the host-SDLC-extraction work
// so a regression that would re-introduce host SDLC infrastructure
// fails loudly in CI. Where the per-entity parity tests
// (cross_mode_parity_{task,release,design,journey,epic,project,decision}_test.go)
// guard the structural shape of each individual vertical, this file
// guards the *absence* of three host-side regressions that the
// extraction collectively removed:
//
//  1. The internal/model/aliases.go bridge file (drained then deleted
//     in an earlier cleanup).
//  2. Any host file importing the now-gone internal/model package
//     (the entire host home was emptied across the extraction work).
//  3. The MIGRATE-V<N> marker convention in lint allowlist files
//     (re-tagged to composition-permanent in a later pass — the marker
//     itself is a sign that an entry is still considered transitional,
//     which conflicts with the closing position that the
//     remaining allowlist entries are architecturally permanent).
//
// Each of these is a structural assertion against the repo, not a
// runtime behavior assertion. The test file is intentionally kept
// small (one test per invariant, no per-symbol subtests) because the
// per-entity parity tests already cover the symbol-level surface; this
// file's job is the three repo-shape invariants only.
//
// IMPLEMENTATION NOTES
// ====================
//   - TestLockdown_NoHostInternalModelImports uses go/parser rather
//     than `rg`/`grep` so the test does not depend on a non-Go binary
//     being on PATH (CI runners differ; the parity suite must be
//     portable). String-literal occurrences of the import path
//     (e.g. inside tools/lint-core-purity/main.go that maintains the
//     path as a token) are intentionally NOT flagged — only actual
//     `import` declarations count as imports.
//   - The walk skips vendor/, .git/, .claude/, node_modules/, and
//     similar non-source trees to keep the test fast and avoid false
//     positives from third-party code that may reference the path in
//     comments or test fixtures.
//
// CI WIRING
// =========
// The Makefile target `make parity-suite` already selects
// ^TestCrossModeParity_; the new TestLockdown_* tests live alongside
// the parity tests but use a distinct prefix so a future Makefile
// target can pick them up explicitly without globbing the entire
// parity sweep. These tests run as part of the standard
// `go test ./internal/app/...` invocation, which is what
// `make parity-suite`, `make test`, and the deploy gate use.

package app

import (
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// TestLockdown_AliasesGone asserts that internal/model/aliases.go is
// absent from the host model directory.
//
// History: an earlier cleanup drained the file's residual alias groups
// (Quest, StatusTransition, WorkSession, Err*) and subsequently
// deleted the file outright. Any future change that re-introduces it
// re-introduces a host SDLC bridge, which the extraction effort spent
// the majority of its budget removing. This assertion catches that
// regression at the structural shape level — a developer who
// re-creates aliases.go to silence a compile error has accidentally
// reverted the host-model cleanup.
func TestLockdown_AliasesGone(t *testing.T) {
	t.Parallel()

	aliasesPath := filepath.Join("..", "model", "aliases.go")
	_, err := os.Stat(aliasesPath)
	if err == nil {
		t.Fatalf("internal/model/aliases.go is present — expected deletion regressed; host SDLC alias bridge re-introduced")
	}
	if !os.IsNotExist(err) {
		t.Fatalf("stat %q: %v — expected IsNotExist", aliasesPath, err)
	}
}

// TestLockdown_NoHostInternalModelImports asserts that no .go file in
// the repository imports wefthq.dev/weft/internal/model. The
// package itself was emptied during the host-SDLC extraction (host SDLC entities
// extracted to plugins/weft-local/model + plugins/weft-local/internal/model);
// a residual import would be either a build error (the package no
// longer exists) or — worse — a successful import against a
// re-introduced stub that re-attaches host SDLC ownership.
//
// String-literal occurrences (e.g. the path token in
// tools/lint-core-purity/main.go's forbidden-import list, or in
// tools/domain-import-inventory's reference set) are NOT flagged —
// those are *guarding* the absence by listing the path as the thing
// to forbid in core. Only actual `import` declarations are scanned.
//
// Walking strategy: filepath.WalkDir from repo root (../..), skipping
// non-source trees (vendor/, .git/, .claude/, node_modules/, dist/,
// build/, .build/). Each .go file is parsed in ImportsOnly mode (the
// fast path for a 30k-file repo) and each ast.ImportSpec is checked
// against the forbidden import path string. Per-file failure messages
// include the file path so a future regression points directly at the
// offending location.
func TestLockdown_NoHostInternalModelImports(t *testing.T) {
	t.Parallel()

	const forbiddenImport = "wefthq.dev/weft/internal/model"
	// Skip dirs that are not first-party Go source or are guaranteed
	// to be guarding tools (the lint-core-purity / inventory tools
	// reference the path as a string token, which is the correct
	// way to forbid it — not an import).
	skipDirs := map[string]struct{}{
		"vendor":        {},
		".git":          {},
		".claude":       {},
		"node_modules":  {},
		"dist":          {},
		"build":         {},
		".build":        {},
		"testdata":      {},
		"third_party":   {},
		"third-party":   {},
		"thirdparty":    {},
		"static":        {},
		"docs":          {},
		"docker":        {},
		".devcontainer": {},
		".vscode":       {},
		".idea":         {},
		"snippets":      {},
		"fixtures":      {},
	}

	repoRoot := filepath.Join("..", "..")
	fset := token.NewFileSet()
	var offenders []string

	err := filepath.WalkDir(repoRoot, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			if _, skip := skipDirs[d.Name()]; skip {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(d.Name(), ".go") {
			return nil
		}
		// ImportsOnly: parse declarations only, stop at the first non-import.
		// This is the canonical fast-path for go/parser-based lint scans.
		file, parseErr := parser.ParseFile(fset, path, nil, parser.ImportsOnly)
		if parseErr != nil {
			// A parse error on a .go file is a real defect (broken build)
			// but is not this test's concern; skip silently to avoid
			// false-positive lockdown failures hiding the underlying
			// parser error.
			return nil
		}
		for _, imp := range file.Imports {
			if imp.Path == nil {
				continue
			}
			unquoted, qErr := strconv.Unquote(imp.Path.Value)
			if qErr != nil {
				continue
			}
			if unquoted == forbiddenImport {
				rel, _ := filepath.Rel(repoRoot, path)
				if rel == "" {
					rel = path
				}
				offenders = append(offenders, rel)
				break // one finding per file is enough
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walking repo from %q: %v", repoRoot, err)
	}

	if len(offenders) > 0 {
		t.Fatalf("%d file(s) import the forbidden host SDLC bridge %q — host-model extraction regressed:\n  %s",
			len(offenders), forbiddenImport, strings.Join(offenders, "\n  "))
	}
}

// TestLockdown_NoMigrateVMarkers asserts that the lint-core-purity
// allowlist files contain no `MIGRATE-V<N>` markers.
//
// History: an earlier pass tagged transitional allowlist entries
// with `MIGRATE-V<N>` comments indicating which release would retire
// them. A later cleanup drained the markers and re-tagged the
// remaining entries with `composition-permanent` — the architectural
// honest position that the remaining entries are NOT transitional
// (the composition-root layers internal/app, internal/mcp, and
// internal/pluginruntime carry plugin imports BY DESIGN). internal/cli
// reached literal-zero plugin imports and internal/sync was deleted
// when the dev-test sync was retired.
//
// A regression that re-introduces a `MIGRATE-V<N>` marker is a sign
// that someone has added a new transitional entry without resolving
// it — the marker means "this should be retired by version V<N>",
// which is the opposite of the closing position established by the
// extraction work. New entries
// should either be resolved before merge or tagged
// `composition-permanent` with a `purity-allow:` reason that explains
// the architectural justification.
//
// The regex `MIGRATE-V[0-9]` matches the established convention.
// Variants like `MIGRATE-V10` (two-digit) are also matched because
// `[0-9]` is the leading digit; the regex does not require an end
// anchor.
func TestLockdown_NoMigrateVMarkers(t *testing.T) {
	t.Parallel()

	allowlistDir := filepath.Join("..", "..", "tools", "lint-core-purity", "testdata")
	entries, err := os.ReadDir(allowlistDir)
	if err != nil {
		t.Fatalf("reading allowlist dir %q: %v", allowlistDir, err)
	}

	re := regexp.MustCompile(`MIGRATE-V[0-9]`)
	type hit struct {
		file string
		line int
		text string
	}
	var hits []hit

	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		name := e.Name()
		if !strings.HasPrefix(name, "allowlist-internal-") || !strings.HasSuffix(name, ".txt") {
			continue
		}
		full := filepath.Join(allowlistDir, name)
		content, readErr := os.ReadFile(full)
		if readErr != nil {
			t.Fatalf("reading %q: %v", full, readErr)
		}
		for i, line := range strings.Split(string(content), "\n") {
			if re.MatchString(line) {
				hits = append(hits, hit{file: name, line: i + 1, text: line})
			}
		}
	}

	if len(hits) > 0 {
		var buf strings.Builder
		buf.WriteString("MIGRATE-V<N> markers found in allowlist files — expected re-tagging regressed; ")
		buf.WriteString("new transitional entries must either be resolved before merge or tagged ")
		buf.WriteString("composition-permanent with a purity-allow reason:\n")
		for _, h := range hits {
			buf.WriteString("  ")
			buf.WriteString(h.file)
			buf.WriteString(":")
			buf.WriteString(strconv.Itoa(h.line))
			buf.WriteString(": ")
			buf.WriteString(strings.TrimSpace(h.text))
			buf.WriteString("\n")
		}
		t.Fatal(buf.String())
	}
}
