package main

// Pending-fail purity tests for generic host import allowlists.
//
// Historical background: this file began as a PENDING-FAIL gate while
// internal/service and internal/cli still carried transitional SDLC-domain
// imports. The remaining tests now protect two surfaces:
//
//   - Exemptable composition surfaces such as internal/cli,
//     internal/servicetest, and internal/pluginruntime keep bidirectional
//     allowlist coverage for their sanctioned entries.
//
//   - The hard-fail no-exemption packages — core, internal/app,
//     internal/daemon, internal/executor, internal/mcp, internal/plugin,
//     internal/process, and internal/service — stay structurally unable to
//     exempt plugin, SDLC-domain, or sdlc-contract imports.
//
// The scanner intentionally reuses the existing forbiddenImportRules from
// main.go — that is the canonical definition of "weft-local/domain" for
// this repo. Forking a parallel rule set would let the two definitions drift.

import (
	"errors"
	"fmt"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"

	"wefthq.dev/weft/tools/internal/lintwalk"
)

// allowlistEntry is one parsed line from a pending-fail allowlist file.
// It is an alias of the shared type in allowlist.go so the tests and the
// production lint walk the same data structure.
type allowlistEntry = allowlistEntryShared

// allowlistLineRE is the regex shared with main.go's allowlist loader.
// Both test and production code parse the same line format through the
// same regex — there is no parallel definition. Referenced by
// TestPending_AllowlistParser_RejectsMalformed below to assert the
// canonical regex behaviour without forking it.
var allowlistLineRE = allowlistLineRESrc

// loadAllowlist parses a pending-fail allowlist file. Comment lines (#)
// and blank lines are ignored. Every other line must match
// allowlistLineRE and carry a known phase + non-empty reason; otherwise
// the test fails with a precise diagnostic.
//
// Delegates to the shared parseAllowlistFile in allowlist.go so production
// lint and test gate cannot drift.
func loadAllowlist(t *testing.T, path string) []allowlistEntry {
	t.Helper()
	out, err := parseAllowlistFile(path)
	if err != nil {
		var perr *allowlistParseError
		if errors.As(err, &perr) {
			t.Fatalf("%s:%d: %s\n\tline: %q", perr.Path, perr.SrcLine, perr.Reason, perr.Line)
		}
		t.Fatalf("load allowlist %s: %v", path, err)
	}
	return out
}

// foundImport is one weft-local/domain import discovered by scanForbiddenImports.
type foundImport struct {
	file       string // path relative to repo root
	line       int    // 1-based
	importPath string
}

func (fi foundImport) key() string {
	return fmt.Sprintf("%s:%d:%s", fi.file, fi.line, fi.importPath)
}

// scanForbiddenImports walks subDir (relative to repoRootDir), parses every
// production *.go file, and returns every import whose path matches one of
// the existing forbiddenImportRules prefixes from main.go.
//
// Production files only: _test.go files are skipped because the existing
// lint guard also exempts tests from import-direction checks (tests
// legitimately import plugin packages for parity fixtures).
//
// We intentionally do NOT honour purity-allow markers here. The pending-fail
// gate uses the dedicated allowlist file as its source of truth. Mixing
// inline markers with the allowlist file would create two parallel exemption
// surfaces and let drift hide between them.
func scanForbiddenImports(t *testing.T, repoRootDir, subDir string) []foundImport {
	t.Helper()
	rootAbs := filepath.Join(repoRootDir, subDir)
	if _, err := os.Stat(rootAbs); err != nil {
		t.Fatalf("stat %s: %v", rootAbs, err)
	}

	var found []foundImport
	walkErr := filepath.WalkDir(rootAbs, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			// Same skip predicate as the production lint walk — shared via
			// lintwalk so the test gate and the hard gate cannot drift.
			if lintwalk.SkipDir(d.Name()) {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") {
			return nil
		}
		if strings.HasSuffix(path, "_test.go") {
			return nil
		}
		fset := token.NewFileSet()
		f, err := parser.ParseFile(fset, path, nil, parser.ImportsOnly)
		if err != nil {
			return fmt.Errorf("parse %s: %w", path, err)
		}
		rel, err := filepath.Rel(repoRootDir, path)
		if err != nil {
			return fmt.Errorf("rel %s: %w", path, err)
		}
		rel = filepath.ToSlash(rel)
		for _, spec := range f.Imports {
			importPath := strings.Trim(spec.Path.Value, "`\"")
			if !isForbiddenImportPath(importPath) {
				continue
			}
			pos := fset.Position(spec.Path.Pos())
			found = append(found, foundImport{
				file:       rel,
				line:       pos.Line,
				importPath: importPath,
			})
		}
		return nil
	})
	if walkErr != nil {
		t.Fatalf("walk %s: %v", rootAbs, walkErr)
	}
	sort.Slice(found, func(i, j int) bool {
		if found[i].file != found[j].file {
			return found[i].file < found[j].file
		}
		if found[i].line != found[j].line {
			return found[i].line < found[j].line
		}
		return found[i].importPath < found[j].importPath
	})
	return found
}

// isForbiddenImportPath reuses the canonical forbiddenImportRules from
// main.go — matched through the same importPathMatchesRule the hard gate
// uses — so the pending-fail gate sees exactly the same set of imports the
// hard gate would forbid in a generic host package. A bare prefix match
// would over-match (e.g. ".../weft-localfoo") and let the two definitions
// of "forbidden import" drift.
func isForbiddenImportPath(importPath string) bool {
	for _, rule := range forbiddenImportRules {
		if importPathMatchesRule(importPath, rule.prefix) {
			return true
		}
	}
	return false
}

// assertAllowlistMatchesImports asserts bidirectional consistency between
// the on-disk allowlist file and the live set of imports. The test fails
// loudly with file-anchored diagnostics when either side has an entry the
// other lacks.
func assertAllowlistMatchesImports(t *testing.T, label, allowlistPath string, allowlist []allowlistEntry, found []foundImport) {
	t.Helper()

	allowed := make(map[string]allowlistEntry, len(allowlist))
	for _, e := range allowlist {
		if existing, ok := allowed[e.key()]; ok {
			t.Errorf("%s allowlist %s:%d duplicates entry first seen at line %d (key=%s)", label, allowlistPath, e.srcLine, existing.srcLine, e.key())
			continue
		}
		allowed[e.key()] = e
	}

	live := make(map[string]foundImport, len(found))
	for _, fi := range found {
		live[fi.key()] = fi
	}

	// Forward direction: every live import must be on the allowlist. A
	// missing entry means a developer added a new weft-local/domain import
	// without recording the migration plan.
	var missing []string
	for _, fi := range found {
		if _, ok := allowed[fi.key()]; !ok {
			missing = append(missing, fi.key())
		}
	}
	if len(missing) > 0 {
		sort.Strings(missing)
		var b strings.Builder
		fmt.Fprintf(&b, "%s: %d new weft-local/domain import(s) not on the allowlist.\n", label, len(missing))
		fmt.Fprintf(&b, "Each new import must be added to %s with an explicit tag\n", allowlistPath)
		fmt.Fprintf(&b, "(or — preferred — removed and replaced with a plugin-owned alternative).\n")
		fmt.Fprintf(&b, "Suggested allowlist line(s) — pick the tag flavor that matches the architectural intent:\n")
		fmt.Fprintf(&b, "  - KEEP-PERMANENT-<CLASS>:<reason>  — composition root / sync engine / test fixture\n")
		fmt.Fprintf(&b, "      classes: %s\n", strings.Join(validPermClasses(), ", "))
		fmt.Fprintf(&b, "  - MIGRATE-V<phase>:<reason>        — transitional debt awaiting migration\n")
		fmt.Fprintf(&b, "      phases:  %s\n", strings.Join(validPhases(), ", "))
		for _, k := range missing {
			fmt.Fprintf(&b, "  %s # KEEP-PERMANENT-<CLASS>: <reason>   # OR   %s # MIGRATE-V<phase>: <reason>\n", k, k)
		}
		t.Fatal(b.String())
	}

	// Reverse direction: every allowlist entry must correspond to a real
	// import. A stale entry means an import was migrated away but the
	// allowlist still claims it exists — the diff should always show the
	// allowlist entry deletion in the same PR as the migration.
	var stale []allowlistEntry
	for _, e := range allowlist {
		if _, ok := live[e.key()]; !ok {
			stale = append(stale, e)
		}
	}
	if len(stale) > 0 {
		sort.Slice(stale, func(i, j int) bool { return stale[i].srcLine < stale[j].srcLine })
		var b strings.Builder
		fmt.Fprintf(&b, "%s: %d stale allowlist entry/entries in %s — remove them to reflect migrated imports:\n", label, len(stale), allowlistPath)
		for _, e := range stale {
			fmt.Fprintf(&b, "  %s:%d  %s\n", allowlistPath, e.srcLine, e.key())
		}
		t.Fatal(b.String())
	}
}

// TestPending_InternalService_MatchesAllowlist gates new weft-local/domain
// imports from internal/service against the recorded allowlist snapshot.
func TestPending_InternalService_MatchesAllowlist(t *testing.T) {
	root := repoRoot(t)
	allowlistPath := filepath.Join(root, "tools/lint-core-purity/testdata/allowlist-internal-service.txt")
	allow := loadAllowlist(t, allowlistPath)
	found := scanForbiddenImports(t, root, "internal/service")
	assertAllowlistMatchesImports(t, "internal/service", "tools/lint-core-purity/testdata/allowlist-internal-service.txt", allow, found)
}

// TestPending_InternalCLI_MatchesAllowlist gates new weft-local/domain
// imports from internal/cli (and any nested package under it) against
// the recorded allowlist snapshot.
func TestPending_InternalCLI_MatchesAllowlist(t *testing.T) {
	root := repoRoot(t)
	allowlistPath := filepath.Join(root, "tools/lint-core-purity/testdata/allowlist-internal-cli.txt")
	allow := loadAllowlist(t, allowlistPath)
	found := scanForbiddenImports(t, root, "internal/cli")
	assertAllowlistMatchesImports(t, "internal/cli", "tools/lint-core-purity/testdata/allowlist-internal-cli.txt", allow, found)
}

// TestPending_InternalApp_MatchesAllowlist gates new weft-local/domain
// imports from internal/app (and any nested package under it) against
// the recorded allowlist snapshot. An earlier change seeded this allowlist
// after removing internal/storage/memory from app_quest.go; later tightening
// passes drop the remaining internal/service / internal/storage entries from
// the list as those host call sites move behind plugin services.
func TestPending_InternalApp_MatchesAllowlist(t *testing.T) {
	root := repoRoot(t)
	allowlistPath := filepath.Join(root, "tools/lint-core-purity/testdata/allowlist-internal-app.txt")
	allow := loadAllowlist(t, allowlistPath)
	found := scanForbiddenImports(t, root, "internal/app")
	assertAllowlistMatchesImports(t, "internal/app", "tools/lint-core-purity/testdata/allowlist-internal-app.txt", allow, found)
}

// TestPending_InternalMCP_MatchesAllowlist gates new weft-local/domain
// imports from internal/mcp (and any nested package under it) against
// the recorded allowlist snapshot. An earlier change seeded this allowlist
// after removing internal/storage/sqlite from daemon_enqueue.go; the
// remaining internal/model + internal/service entries retire in a later
// CLI/MCP plugin-owned migration.
func TestPending_InternalMCP_MatchesAllowlist(t *testing.T) {
	root := repoRoot(t)
	allowlistPath := filepath.Join(root, "tools/lint-core-purity/testdata/allowlist-internal-mcp.txt")
	allow := loadAllowlist(t, allowlistPath)
	found := scanForbiddenImports(t, root, "internal/mcp")
	assertAllowlistMatchesImports(t, "internal/mcp", "tools/lint-core-purity/testdata/allowlist-internal-mcp.txt", allow, found)
}

func TestPending_HardFailPackages_RejectSyntheticPluginImport(t *testing.T) {
	const importPath = "wefthq.dev/weft/plugins/weft-local/storage"

	for _, dir := range hardFailNoExemptionDirs {
		t.Run(dir, func(t *testing.T) {
			root := t.TempDir()
			fixtureDir := filepath.Join(root, filepath.FromSlash(dir))
			if err := os.MkdirAll(fixtureDir, 0o755); err != nil {
				t.Fatalf("mkdir fixture dir: %v", err)
			}
			src := fmt.Sprintf("package fixture\n\nimport _ %q\n", importPath)
			if err := os.WriteFile(filepath.Join(fixtureDir, "fixture.go"), []byte(src), 0o644); err != nil {
				t.Fatalf("write fixture: %v", err)
			}

			idx := newAllowlistIndex()
			idx.keys[dir+"/fixture.go:3:"+importPath] = true

			got, err := lintWithAllowlist(fixtureDir, root, idx)
			if err != nil {
				t.Fatalf("lint: %v", err)
			}
			if len(got) < 1 {
				t.Fatalf("expected hard-fail package %s to reject allowlisted plugin import", dir)
			}
			for _, v := range got {
				if v.name == importPath && v.allowlisted {
					t.Fatalf("hard-fail package %s marked %s as allowlisted: %+v", dir, importPath, got)
				}
			}
		})
	}
}

func TestPending_HardFailPackages_HaveNoLiveAllowlistEntries(t *testing.T) {
	root := repoRoot(t)
	paths, err := filepath.Glob(filepath.Join(root, "tools/lint-core-purity/testdata/allowlist-internal-*.txt"))
	if err != nil {
		t.Fatalf("glob allowlist files: %v", err)
	}
	if len(paths) == 0 {
		t.Fatalf("no allowlist files found")
	}

	var offenders []string
	for _, path := range paths {
		for _, e := range loadAllowlist(t, path) {
			if isHardFailNoExemptionFile(e.file) {
				rel, _ := filepath.Rel(root, path)
				offenders = append(offenders, fmt.Sprintf("%s:%d %s", filepath.ToSlash(rel), e.srcLine, e.key()))
			}
		}
	}
	if len(offenders) > 0 {
		sort.Strings(offenders)
		t.Fatalf("hard-fail packages must not have live allowlist entries:\n%s", strings.Join(offenders, "\n"))
	}
}

func TestPending_HardFailDirs_GoShellParity(t *testing.T) {
	root := repoRoot(t)
	data, err := os.ReadFile(filepath.Join(root, "internal/scripts/lint-core-purity-imports"))
	if err != nil {
		t.Fatalf("read shell guard: %v", err)
	}
	re := regexp.MustCompile(`(?s)hard_fail_no_exemption_dirs=\(\s*(.*?)\s*\)`)
	m := re.FindSubmatch(data)
	if m == nil {
		t.Fatalf("shell guard missing hard_fail_no_exemption_dirs array")
	}
	got := strings.Fields(string(m[1]))
	assertSameStringSet(t, "hard_fail_no_exemption_dirs", got, hardFailNoExemptionDirs)
}

// TestPending_ForceToAllowlistDirs_GoShellParity pins the force-to-allowlist
// plugin-import set (cli/pluginruntime/sync) in lockstep across the Go scanner
// and the bash guard. If the two arrays drift, an inline
// purity-allow:plugin-import marker could be honored by one tool but not the
// other, re-opening the exit-gate bypass this set exists to close.
func TestPending_ForceToAllowlistDirs_GoShellParity(t *testing.T) {
	root := repoRoot(t)
	data, err := os.ReadFile(filepath.Join(root, "internal/scripts/lint-core-purity-imports"))
	if err != nil {
		t.Fatalf("read shell guard: %v", err)
	}
	re := regexp.MustCompile(`(?s)force_to_allowlist_plugin_import_dirs=\(\s*(.*?)\s*\)`)
	m := re.FindSubmatch(data)
	if m == nil {
		t.Fatalf("shell guard missing force_to_allowlist_plugin_import_dirs array")
	}
	got := strings.Fields(string(m[1]))
	assertSameStringSet(t, "force_to_allowlist_plugin_import_dirs", got, forceToAllowlistPluginImportDirs)
}

func assertSameStringSet(t *testing.T, label string, got, want []string) {
	t.Helper()
	gotSet := map[string]bool{}
	for _, v := range got {
		gotSet[strings.Trim(v, `"'`)] = true
	}
	wantSet := map[string]bool{}
	for _, v := range want {
		wantSet[v] = true
	}
	var missing []string
	for v := range wantSet {
		if !gotSet[v] {
			missing = append(missing, v)
		}
	}
	var extra []string
	for v := range gotSet {
		if !wantSet[v] {
			extra = append(extra, v)
		}
	}
	sort.Strings(missing)
	sort.Strings(extra)
	if len(missing) > 0 || len(extra) > 0 {
		t.Fatalf("%s drift: missing=%v extra=%v", label, missing, extra)
	}
}

// TestPending_Allowlist_PhaseDistribution surfaces the per-tag
// distribution so a PR reviewer can see at a glance how many imports
// each migration phase still owes vs. how many entries are now
// formally classified as permanent. It is informational — it never
// fails — but it keeps the counts visible in test output.
//
// Tag flavor is now MIGRATE-V<phase> or KEEP-PERMANENT-<CLASS>.
// Buckets are reported separately so the OSS-readiness invariant
// ("no MIGRATE-V<N> entries remain") is auditable here.
func TestPending_Allowlist_PhaseDistribution(t *testing.T) {
	root := repoRoot(t)
	for _, c := range []struct {
		label string
		path  string
	}{
		{"internal/service", filepath.Join(root, "tools/lint-core-purity/testdata/allowlist-internal-service.txt")},
		{"internal/cli", filepath.Join(root, "tools/lint-core-purity/testdata/allowlist-internal-cli.txt")},
		{"internal/app", filepath.Join(root, "tools/lint-core-purity/testdata/allowlist-internal-app.txt")},
		{"internal/mcp", filepath.Join(root, "tools/lint-core-purity/testdata/allowlist-internal-mcp.txt")},
		{"internal/pluginruntime", filepath.Join(root, "tools/lint-core-purity/testdata/allowlist-internal-pluginruntime.txt")},
		{"internal/servicetest", filepath.Join(root, "tools/lint-core-purity/testdata/allowlist-internal-servicetest.txt")},
	} {
		entries := loadAllowlist(t, c.path)
		phaseCounts := map[string]int{}
		permCounts := map[string]int{}
		for _, e := range entries {
			if e.isPermanent() {
				permCounts[e.permClass]++
			} else {
				phaseCounts[e.phase]++
			}
		}
		var phases []string
		for p := range phaseCounts {
			phases = append(phases, p)
		}
		sort.Strings(phases)
		var classes []string
		for k := range permCounts {
			classes = append(classes, k)
		}
		sort.Strings(classes)
		var b strings.Builder
		fmt.Fprintf(&b, "%s: %d entries", c.label, len(entries))
		for _, p := range phases {
			fmt.Fprintf(&b, "  MIGRATE-V%s=%d", p, phaseCounts[p])
		}
		for _, k := range classes {
			fmt.Fprintf(&b, "  KEEP-PERMANENT-%s=%d", k, permCounts[k])
		}
		t.Log(b.String())
	}
}

// TestPending_GateCatchesNewReviewOrGateDTOImport is the tightening guard. It
// asserts the gate flags a NEW (off-allowlist) production import of any
// weft-local review-or-gate DTO package from outside a plugin package.
//
// An earlier change extracted the review-DTO surface (weft-local/review and
// weft-local/gates/{code,design,plan}) so generic hosts (internal/service,
// internal/cli) consume reviews through the neutral core/result envelope. To
// prevent the extraction from being silently reversed by a future PR, the gate
// must reject a new direct import of any of those four packages from internal/
// cli or internal/service unless the import is explicitly entered on the
// allowlist with a MIGRATE-V<phase> reason.
//
// We exercise each forbidden DTO prefix in a sub-test against an empty
// allowlist so a regression on any one of them surfaces clearly.
func TestPending_GateCatchesNewReviewOrGateDTOImport(t *testing.T) {
	cases := []struct {
		name       string
		importPath string
	}{
		{"weft-local/review", "wefthq.dev/weft/plugins/weft-local/review"},
		{"weft-local/gates/code", "wefthq.dev/weft/plugins/weft-local/gates/code"},
		{"weft-local/gates/design", "wefthq.dev/weft/plugins/weft-local/gates/design"},
		{"weft-local/gates/plan", "wefthq.dev/weft/plugins/weft-local/gates/plan"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			cliDir := filepath.Join(dir, "internal", "cli")
			if err := os.MkdirAll(cliDir, 0o755); err != nil {
				t.Fatalf("mkdir cli dir: %v", err)
			}
			src := fmt.Sprintf("package cli\n\nimport _ %q\n", c.importPath)
			if err := os.WriteFile(filepath.Join(cliDir, "fixture.go"), []byte(src), 0o644); err != nil {
				t.Fatalf("write fixture: %v", err)
			}
			found := scanForbiddenImports(t, dir, "internal/cli")
			if len(found) != 1 {
				t.Fatalf("expected 1 forbidden import detected (%s), got %d: %+v", c.importPath, len(found), found)
			}
			if found[0].importPath != c.importPath {
				t.Fatalf("expected import %s, got %s", c.importPath, found[0].importPath)
			}
			// Empty allowlist — the new import must be flagged as missing.
			allowed := map[string]allowlistEntry{}
			var missing []string
			for _, fi := range found {
				if _, ok := allowed[fi.key()]; !ok {
					missing = append(missing, fi.key())
				}
			}
			if len(missing) != 1 {
				t.Fatalf("expected 1 missing import (off-allowlist %s), got %d: %v", c.importPath, len(missing), missing)
			}
			if !strings.Contains(missing[0], c.importPath) {
				t.Fatalf("missing entry %q does not match expected import %q", missing[0], c.importPath)
			}
		})
	}
}

// TestPending_GateCatchesNewOffendingImport proves the gate works.
//
// We synthesise a fixture tree on a temp dir that contains:
//
//   - An allowlist file that exempts ONE specific import.
//   - A production Go file that imports both the exempt import AND a
//     second weft-local import that is NOT on the allowlist.
//
// The synthetic scan + assertion must produce exactly one "missing"
// finding for the unexempt import. This is the regression guard that
// proves a future PR adding a new weft-local import without updating the
// allowlist will be caught at CI time.
func TestPending_GateCatchesNewOffendingImport(t *testing.T) {
	dir := t.TempDir()

	// Stage a synthetic "internal/cli" tree inside the temp dir.
	cliDir := filepath.Join(dir, "internal", "cli")
	if err := os.MkdirAll(cliDir, 0o755); err != nil {
		t.Fatalf("mkdir cli dir: %v", err)
	}
	src := `package cli

import (
	_ "wefthq.dev/weft/internal/model"
	_ "wefthq.dev/weft/plugins/weft-local/review"
)
`
	srcPath := filepath.Join(cliDir, "fixture.go")
	if err := os.WriteFile(srcPath, []byte(src), 0o644); err != nil {
		t.Fatalf("write fixture: %v", err)
	}

	found := scanForbiddenImports(t, dir, "internal/cli")
	if len(found) != 2 {
		t.Fatalf("expected 2 imports detected (model + weft-local/review), got %d: %+v", len(found), found)
	}

	// Build an allowlist that only exempts internal/model — the
	// weft-local/review import should be flagged as a new offender.
	// We construct entries in-memory rather than writing a tempfile so
	// the test is fully self-contained.
	var modelEntry allowlistEntry
	var reviewLine int
	for _, fi := range found {
		if strings.HasSuffix(fi.importPath, "/internal/model") {
			modelEntry = allowlistEntry{
				file:       fi.file,
				line:       fi.line,
				importPath: fi.importPath,
				phase:      "7.5",
				reason:     "entity service extraction",
				srcLine:    1,
			}
		}
		if strings.Contains(fi.importPath, "/weft-local/review") {
			reviewLine = fi.line
		}
	}
	if modelEntry.importPath == "" {
		t.Fatalf("did not find internal/model import in fixture scan: %+v", found)
	}
	if reviewLine == 0 {
		t.Fatalf("did not find weft-local/review import in fixture scan: %+v", found)
	}

	// Run the same forward-direction check as the production assertion,
	// but here we expect it to identify the review import as missing.
	allowed := map[string]allowlistEntry{modelEntry.key(): modelEntry}
	var missing []string
	for _, fi := range found {
		if _, ok := allowed[fi.key()]; !ok {
			missing = append(missing, fi.key())
		}
	}
	if len(missing) != 1 {
		t.Fatalf("expected exactly 1 missing import (weft-local/review), got %d: %v", len(missing), missing)
	}
	if !strings.Contains(missing[0], "/weft-local/review") {
		t.Fatalf("missing entry %q does not look like the weft-local/review import", missing[0])
	}
	// And the reverse direction (stale check) should be clean — the
	// model entry corresponds to a real import.
	live := map[string]foundImport{}
	for _, fi := range found {
		live[fi.key()] = fi
	}
	if _, ok := live[modelEntry.key()]; !ok {
		t.Fatalf("model allowlist entry not seen in live imports (stale-detector smoke test): %s", modelEntry.key())
	}
}

// TestPending_GateCatchesStaleAllowlistEntry mirrors the new-import test
// but exercises the reverse direction: an allowlist entry that no longer
// matches any real import must be detected as stale.
func TestPending_GateCatchesStaleAllowlistEntry(t *testing.T) {
	dir := t.TempDir()
	cliDir := filepath.Join(dir, "internal", "cli")
	if err := os.MkdirAll(cliDir, 0o755); err != nil {
		t.Fatalf("mkdir cli dir: %v", err)
	}
	src := `package cli

import _ "wefthq.dev/weft/internal/model"
`
	if err := os.WriteFile(filepath.Join(cliDir, "fixture.go"), []byte(src), 0o644); err != nil {
		t.Fatalf("write fixture: %v", err)
	}
	found := scanForbiddenImports(t, dir, "internal/cli")
	if len(found) != 1 {
		t.Fatalf("expected 1 import detected, got %d: %+v", len(found), found)
	}

	// Allowlist claims a SECOND import that doesn't exist in source —
	// the migrated/stale case.
	allow := []allowlistEntry{
		{file: found[0].file, line: found[0].line, importPath: found[0].importPath, phase: "7.5", reason: "entity service extraction", srcLine: 1},
		{file: "internal/cli/ghost.go", line: 9, importPath: "wefthq.dev/weft/plugins/weft-local/review", phase: "7.4", reason: "review DTO extraction", srcLine: 2},
	}
	allowed := map[string]allowlistEntry{}
	for _, e := range allow {
		allowed[e.key()] = e
	}
	live := map[string]foundImport{}
	for _, fi := range found {
		live[fi.key()] = fi
	}
	var stale []allowlistEntry
	for _, e := range allow {
		if _, ok := live[e.key()]; !ok {
			stale = append(stale, e)
		}
	}
	if len(stale) != 1 {
		t.Fatalf("expected exactly 1 stale allowlist entry, got %d: %+v", len(stale), stale)
	}
	if !strings.Contains(stale[0].importPath, "/weft-local/review") {
		t.Fatalf("stale entry %q does not look like the ghost weft-local/review import", stale[0].importPath)
	}
}

// TestPending_AllowlistParser_RejectsMalformed verifies the parser
// surfaces clear diagnostics for the malformed cases the test contract
// promises to catch. We run the parser via a sub-test that captures the
// t.Fatalf calls indirectly using a sub-test panic recovery technique:
// instead we exercise the regex directly on representative bad inputs,
// which is sufficient because loadAllowlist is the only caller and uses
// the same regex.
//
// The regex now accepts a second tag flavor
// (KEEP-PERMANENT-<CLASS>: <reason>) for permanent composition entries.
// The "missing-tag" cases assert that lines lacking BOTH flavors are
// rejected — the historic "missing-migrate-tag" case still uses
// MIGRATE-V7.5 vocabulary because that's the legacy form, and a separate
// "missing-permanent-tag" case asserts the KEEP-PERMANENT form must use a
// known class.
func TestPending_AllowlistParser_RejectsMalformed(t *testing.T) {
	cases := []struct {
		name string
		line string
	}{
		{"missing-line-number", "internal/cli/code.go:wefthq.dev/weft/internal/model # MIGRATE-V7.5: x"},
		{"missing-migrate-tag", "internal/cli/code.go:15:wefthq.dev/weft/internal/model # entity service extraction"},
		{"missing-reason-text", "internal/cli/code.go:15:wefthq.dev/weft/internal/model # MIGRATE-V7.5:"},
		{"no-comment-marker", "internal/cli/code.go:15:wefthq.dev/weft/internal/model MIGRATE-V7.5: x"},
		// KEEP-PERMANENT must use a known class. Lowercase or unknown classes
		// must be rejected by the regex (lowercase) or the validator (unknown).
		{"keep-permanent-missing-reason", "internal/app/app.go:24:wefthq.dev/weft/internal/service # KEEP-PERMANENT-COMPOSITION:"},
		{"keep-permanent-lowercase-class", "internal/app/app.go:24:wefthq.dev/weft/internal/service # KEEP-PERMANENT-composition: lowercase class is not accepted"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if allowlistLineRE.MatchString(c.line) {
				// "missing-reason-text" and "keep-permanent-missing-reason"
				// technically match the structural regex because <reason>
				// is non-greedy and the trailing "$" still anchors. The
				// validator should reject them via the empty-reason
				// branch in parseAllowlistLine instead.
				if c.name != "missing-reason-text" && c.name != "keep-permanent-missing-reason" {
					t.Fatalf("regex unexpectedly accepted malformed line: %q", c.line)
				}
				m := allowlistLineRE.FindStringSubmatch(c.line)
				groups := map[string]string{}
				for i, name := range allowlistLineRE.SubexpNames() {
					if name != "" {
						groups[name] = m[i]
					}
				}
				if strings.TrimSpace(groups["reason"]) != "" {
					t.Fatalf("expected empty reason for %q, got %q", c.line, groups["reason"])
				}
			}
		})
	}
}

// TestPending_AllowlistParser_AcceptsKeepPermanent verifies the
// KEEP-PERMANENT-<CLASS>: <reason> tag flavor parses correctly and
// populates permClass instead of phase. Each known class is exercised so
// validPermClassesSet drift is caught.
func TestPending_AllowlistParser_AcceptsKeepPermanent(t *testing.T) {
	cases := []struct {
		name       string
		line       string
		wantFile   string
		wantImp    string
		wantClass  string
		wantReason string
	}{
		{
			name:       "COMPOSITION",
			line:       "internal/app/app.go:24:wefthq.dev/weft/internal/service # KEEP-PERMANENT-COMPOSITION: internal/app is a composition root that wires the plugin runtime by design",
			wantFile:   "internal/app/app.go",
			wantImp:    "wefthq.dev/weft/internal/service",
			wantClass:  "COMPOSITION",
			wantReason: "internal/app is a composition root that wires the plugin runtime by design",
		},
		{
			name:       "TEST-FIXTURE",
			line:       "internal/servicetest/mockrunner.go:17:wefthq.dev/weft/plugins/weft-local/review # KEEP-PERMANENT-TEST-FIXTURE: shared fixture authors canonical plugin DTOs for fakes",
			wantFile:   "internal/servicetest/mockrunner.go",
			wantImp:    "wefthq.dev/weft/plugins/weft-local/review",
			wantClass:  "TEST-FIXTURE",
			wantReason: "shared fixture authors canonical plugin DTOs for fakes",
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			entry, err := parseAllowlistLine("synthetic", 1, c.line)
			if err != nil {
				t.Fatalf("parse %q: %v", c.line, err)
			}
			if entry.file != c.wantFile {
				t.Errorf("file: got %q want %q", entry.file, c.wantFile)
			}
			if entry.importPath != c.wantImp {
				t.Errorf("importPath: got %q want %q", entry.importPath, c.wantImp)
			}
			if entry.phase != "" {
				t.Errorf("phase: got %q want empty (KEEP-PERMANENT entry)", entry.phase)
			}
			if entry.permClass != c.wantClass {
				t.Errorf("permClass: got %q want %q", entry.permClass, c.wantClass)
			}
			if entry.reason != c.wantReason {
				t.Errorf("reason: got %q want %q", entry.reason, c.wantReason)
			}
			if !entry.isPermanent() {
				t.Errorf("isPermanent() = false; want true")
			}
			wantLabel := "KEEP-PERMANENT-" + c.wantClass
			if entry.tagLabel() != wantLabel {
				t.Errorf("tagLabel() = %q; want %q", entry.tagLabel(), wantLabel)
			}
		})
	}
}

// TestPending_AllowlistParser_RejectsUnknownPermClass asserts the
// validator rejects a syntactically-valid KEEP-PERMANENT entry whose
// class is not in validPermClassesSet, mirroring the unknown-phase
// rejection for MIGRATE-V entries.
//
// SYNC-COMPOSITION is included explicitly: an earlier change retired the
// dev-test sync and abolished the class, so a KEEP-PERMANENT-SYNC-COMPOSITION
// tag must now FAIL to parse — proving the abolition is enforced, not merely
// documented.
func TestPending_AllowlistParser_RejectsUnknownPermClass(t *testing.T) {
	for _, line := range []string{
		"internal/app/app.go:24:wefthq.dev/weft/internal/service # KEEP-PERMANENT-NEWCLASS: some reason",
		"internal/cli/sync.go:15:wefthq.dev/weft/plugins/weft-local/syncengine # KEEP-PERMANENT-SYNC-COMPOSITION: class abolished, must no longer parse",
	} {
		_, err := parseAllowlistLine("synthetic", 1, line)
		if err == nil {
			t.Fatalf("expected parser to reject unknown permanent class for %q, got nil", line)
		}
		var perr *allowlistParseError
		if !errors.As(err, &perr) {
			t.Fatalf("expected *allowlistParseError, got %T: %v", err, err)
		}
		if !strings.Contains(perr.Reason, "unknown permanent class") {
			t.Fatalf("expected 'unknown permanent class' diagnostic, got %q", perr.Reason)
		}
	}
}

// TestPending_AllowlistParser_RejectsUnknownPhase asserts the validator
// rejects a syntactically-valid MIGRATE-V entry whose phase is not in
// validPhasesSet. The phase whitelist is intentionally near-empty (only a
// synthetic sentinel) post-no-privileged-plugin, so any real-looking phase
// must be rejected with an actionable "unknown migration phase" diagnostic.
func TestPending_AllowlistParser_RejectsUnknownPhase(t *testing.T) {
	line := "internal/cli/code.go:15:wefthq.dev/weft/internal/model # MIGRATE-V7.5: stale phase no longer enumerated"
	_, err := parseAllowlistLine("synthetic", 1, line)
	if err == nil {
		t.Fatalf("expected parser to reject unknown migration phase, got nil")
	}
	var perr *allowlistParseError
	if !errors.As(err, &perr) {
		t.Fatalf("expected *allowlistParseError, got %T: %v", err, err)
	}
	if !strings.Contains(perr.Reason, "unknown migration phase") {
		t.Fatalf("expected 'unknown migration phase' diagnostic, got %q", perr.Reason)
	}
}

// TestOffInventoryWeftLocalImportSelfTest is a standalone self-test that
// proves the forbidden-plugin-import scan fires on a representative
// off-allowlist weft-local import in internal/cli and surfaces the missing
// allowlist key. It depends on no external fixtures or generators — the
// migration-era v8-exempt-surfaces fixtures and the v8-domain-coupling
// inventory generator were retired once the live coupling-inventory
// mechanism became tools/lint-core-purity report mode + exit_gate.go.
func TestOffInventoryWeftLocalImportSelfTest(t *testing.T) {
	dir := t.TempDir()
	cliDir := filepath.Join(dir, "internal", "cli")
	if err := os.MkdirAll(cliDir, 0o755); err != nil {
		t.Fatalf("mkdir cli fixture: %v", err)
	}
	src := `package cli

import _ "wefthq.dev/weft/plugins/weft-local/runtimegates"
`
	if err := os.WriteFile(filepath.Join(cliDir, "fixture.go"), []byte(src), 0o644); err != nil {
		t.Fatalf("write cli fixture: %v", err)
	}
	found := scanForbiddenImports(t, dir, "internal/cli")
	if len(found) != 1 {
		t.Fatalf("expected one forbidden weft-local import, got %d: %+v", len(found), found)
	}
	if !strings.Contains(found[0].importPath, "plugins/weft-local") {
		t.Fatalf("expected weft-local import, got %+v", found[0])
	}

	var missing []string
	for _, fi := range found {
		missing = append(missing, fi.key())
	}
	if len(missing) != 1 || !strings.Contains(missing[0], "plugins/weft-local/runtimegates") {
		t.Fatalf("off-inventory import did not produce expected missing allowlist entry: %v", missing)
	}
}

// Hard-fail policy is only consulted for files reached by the host scan.
func TestPending_ShellHardFailDirsAreScanned(t *testing.T) {
	// The Boundary B/C host scope moved into the shared file
	// tools/lint-core-purity/host-scan-dirs.txt, read by both the shell import
	// guard and the AST guard. Load it through the same loader production uses
	// rather than re-parsing it, so this test cannot drift from the guard.
	hosts := mustLoadHostScanDirs(t, repoRoot(t))
	for _, hard := range hardFailNoExemptionDirs {
		covered := false
		for _, host := range hosts {
			covered = covered || hard == host || strings.HasPrefix(hard, host+"/")
		}
		if !covered {
			t.Errorf("hard-fail directory %s is not scanned by host-scan-dirs.txt", hard)
		}
	}
}
