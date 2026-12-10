package main

import (
	"bytes"
	"path/filepath"
	"strings"
	"testing"
)

// TestHostTestEnforce_RealRepoIsClean pins the R3 G-track end state: the host
// test tree (core/ + internal/) carries ZERO imports of plugins/weft-local.
// G1-G3 migrated every test to neutral fakes or relocated it into the plugin;
// G4 deleted the last deliberate probe (its compile-time shape assertion is
// duplicated in production code at plugins/weft-local/queue_provider.go).
func TestHostTestEnforce_RealRepoIsClean(t *testing.T) {
	repoRoot, err := findRepoRoot()
	if err != nil {
		t.Fatalf("findRepoRoot: %v", err)
	}
	imports, err := scanHostTestImports(repoRoot, hostTestReportScanDirs)
	if err != nil {
		t.Fatalf("scanHostTestImports: %v", err)
	}
	if len(imports) != 0 {
		for _, imp := range imports {
			t.Errorf("unexpected host-test import: %s:%d: %s", reportFile(repoRoot, imp.file), imp.line, imp.importPath)
		}
		t.Fatalf("host test tree has %d plugins/weft-local import(s); want 0", len(imports))
	}
}

// TestHostTestEnforce_SeededImport_FailsEnforceMode is the NO-STUB proof: a
// deliberately seeded _test.go importing plugins/weft-local must make the
// default enforce mode exit non-zero with a forbidden-host-test-import
// violation. If enforce mode silently skipped test files, this test would
// catch the regression.
func TestHostTestEnforce_SeededImport_FailsEnforceMode(t *testing.T) {
	root := t.TempDir()
	writeTempGoFile(t, root, "z/offender_test.go", `package z

import _ "wefthq.dev/weft/plugins/weft-local/internal/model"
`)

	var stdout, stderr bytes.Buffer
	code := runCLI(&stdout, &stderr, cliOptions{
		dir:    filepath.Join(root, "z"),
		mode:   modeEnforce,
		scope:  scopeHardGate,
		format: formatText,
	})
	if code != 1 {
		t.Fatalf("enforce mode with seeded host-test plugin import: exit code = %d, want 1\nstdout:\n%s\nstderr:\n%s", code, stdout.String(), stderr.String())
	}
	if !strings.Contains(stderr.String(), "forbidden-host-test-import") {
		t.Fatalf("enforce mode stderr missing forbidden-host-test-import:\n%s", stderr.String())
	}
	if !strings.Contains(stderr.String(), "wefthq.dev/weft/plugins/weft-local/internal/model") {
		t.Fatalf("enforce mode stderr missing offending import path:\n%s", stderr.String())
	}
}

// TestHostTestEnforce_RemovingImport_Passes is the other half of the
// behavioral contract: the same fixture without the plugin import (and with
// an unrelated test import, which must stay permitted) exits zero.
func TestHostTestEnforce_RemovingImport_Passes(t *testing.T) {
	root := t.TempDir()
	writeTempGoFile(t, root, "z/clean_test.go", `package z

import (
	"testing"

	_ "wefthq.dev/weft/internal/testutil/fixture"
)

func TestClean(t *testing.T) {}
`)

	var stdout, stderr bytes.Buffer
	code := runCLI(&stdout, &stderr, cliOptions{
		dir:    filepath.Join(root, "z"),
		mode:   modeEnforce,
		scope:  scopeHardGate,
		format: formatText,
	})
	if code != 0 {
		t.Fatalf("enforce mode on clean fixture: exit code = %d, want 0\nstdout:\n%s\nstderr:\n%s", code, stdout.String(), stderr.String())
	}
}

// TestHostTestEnforce_ReportModeStillExitsZero pins that the inventory mode
// keeps its report-only contract (exit 0 even with findings) so diagnostic
// consumers are unaffected by the enforce flip.
func TestHostTestEnforce_ReportModeStillExitsZero(t *testing.T) {
	root := t.TempDir()
	writeTempGoFile(t, root, "z/offender_test.go", `package z

import _ "wefthq.dev/weft/plugins/weft-local/internal/model"
`)

	var stdout, stderr bytes.Buffer
	code := runCLI(&stdout, &stderr, cliOptions{
		dir:    filepath.Join(root, "z"),
		mode:   modeHostTestReport,
		scope:  scopeHardGate,
		format: formatText,
	})
	if code != 0 {
		t.Fatalf("host-test-report mode: exit code = %d, want 0\nstderr:\n%s", code, stderr.String())
	}
	if !strings.Contains(stdout.String(), "host-test-import: wefthq.dev/weft/plugins/weft-local/internal/model") {
		t.Fatalf("host-test-report stdout missing finding:\n%s", stdout.String())
	}
}
