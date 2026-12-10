package main

import (
	"os"
	"path/filepath"
	"sort"
	"testing"
)

// TestExitGate_PassesOnRealRepo asserts the committed per-package allowlists
// satisfy the services-track exit gate: zero KEEP-PERMANENT-COMPOSITION
// exemptions remain on the production subset of the exit-gate packages.
// (The sanctioned TEST-FIXTURE servicetest entries are permitted and must NOT
// trip the gate. SYNC-COMPOSITION was later abolished.)
func TestExitGate_PassesOnRealRepo(t *testing.T) {
	repoRoot, err := findRepoRoot()
	if err != nil {
		t.Fatalf("findRepoRoot: %v", err)
	}
	violations, err := runExitGate(repoRoot)
	if err != nil {
		t.Fatalf("runExitGate: %v", err)
	}
	if len(violations) != 0 {
		for _, v := range violations {
			t.Errorf("unexpected exit-gate violation: %s", v.String())
		}
		t.Fatalf("exit gate reported %d production COMPOSITION exemption(s); want 0", len(violations))
	}
}

// writeExitGateAllowlist writes a single allowlist file under a synthetic repo
// root's tools/lint-core-purity/testdata directory so runExitGate (which keys
// off exitGateAllowlistFor) loads it.
func writeExitGateAllowlist(t *testing.T, root, pkgName, body string) {
	t.Helper()
	dir := filepath.Join(root, "tools", "lint-core-purity", "testdata")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("mkdir testdata: %v", err)
	}
	path := filepath.Join(dir, "allowlist-internal-"+pkgName+".txt")
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatalf("write allowlist: %v", err)
	}
}

// TestExitGate_FailsOnSeededComposition is the NO-STUB proof: a deliberately
// seeded KEEP-PERMANENT-COMPOSITION plugin exemption on a production file in
// one of the six packages must trip the gate. If this test passes only because
// the gate is a no-op, it would not catch the seeded entry.
func TestExitGate_FailsOnSeededComposition(t *testing.T) {
	root := t.TempDir()
	writeExitGateAllowlist(t, root, "cli",
		"internal/cli/seeded.go:42:wefthq.dev/weft/plugins/weft-local/model # KEEP-PERMANENT-COMPOSITION: deliberately seeded composition exemption to prove the exit gate fails closed\n")

	violations, err := runExitGate(root)
	if err != nil {
		t.Fatalf("runExitGate: %v", err)
	}
	if len(violations) != 1 {
		t.Fatalf("seeded COMPOSITION exemption: got %d violation(s), want 1; violations=%v", len(violations), violations)
	}
	v := violations[0]
	if v.importFile != "internal/cli/seeded.go" || v.importLine != 42 || v.permClass != "COMPOSITION" {
		t.Fatalf("unexpected violation shape: %+v", v)
	}
	if v.allowlistFile != exitGateAllowlistFor("internal/cli") {
		t.Fatalf("violation allowlistFile = %q, want %q", v.allowlistFile, exitGateAllowlistFor("internal/cli"))
	}
}

// TestExitGate_PermitsSanctionedClasses asserts TEST-FIXTURE entries on
// production files are permitted (not violations). SYNC-COMPOSITION was
// later abolished (it is no longer a valid permClass).
func TestExitGate_PermitsSanctionedClasses(t *testing.T) {
	cases := []struct {
		name    string
		pkgName string
		body    string
	}{
		{
			name:    "test_fixture",
			pkgName: "servicetest",
			body:    "internal/servicetest/mockrunner.go:17:wefthq.dev/weft/plugins/weft-local/review # KEEP-PERMANENT-TEST-FIXTURE: shared service test fixture authors canonical plugin review DTOs by design\n",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			writeExitGateAllowlist(t, root, tc.pkgName, tc.body)
			violations, err := runExitGate(root)
			if err != nil {
				t.Fatalf("runExitGate: %v", err)
			}
			if len(violations) != 0 {
				t.Fatalf("sanctioned class should not trip the gate; got %v", violations)
			}
		})
	}
}

// TestExitGate_IgnoresTestFiles asserts a COMPOSITION exemption whose target is
// a *_test.go file is exempt (test code may import plugins for parity fixtures).
func TestExitGate_IgnoresTestFiles(t *testing.T) {
	root := t.TempDir()
	writeExitGateAllowlist(t, root, "cli",
		"internal/cli/root_test.go:74:wefthq.dev/weft/plugins/weft-local/model # KEEP-PERMANENT-COMPOSITION: composition exemption on a test file should be ignored by the production-subset gate\n")

	violations, err := runExitGate(root)
	if err != nil {
		t.Fatalf("runExitGate: %v", err)
	}
	if len(violations) != 0 {
		t.Fatalf("COMPOSITION exemption on a _test.go file should be ignored; got %v", violations)
	}
}

// TestExitGate_CoversServicesTrackPackages pins the exit-gate package set so a
// future edit cannot silently shrink the boundary. internal/sync was removed
// when the dev-test sync was retired and the package deleted.
func TestExitGate_CoversServicesTrackPackages(t *testing.T) {
	want := []string{
		"internal/app",
		"internal/cli",
		"internal/mcp",
		"internal/pluginruntime",
		"internal/service",
	}
	got := append([]string(nil), exitGatePackages...)
	sort.Strings(got)
	sort.Strings(want)
	if len(got) != len(want) {
		t.Fatalf("exitGatePackages = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("exitGatePackages = %v, want %v", got, want)
		}
	}
}

// TestExitGate_AllPackagesHaveAllowlistFiles asserts every exit-gate package
// maps to a real committed allowlist file, so the gate is never silently
// skipping a package because of a path typo.
func TestExitGate_AllPackagesHaveAllowlistFiles(t *testing.T) {
	repoRoot, err := findRepoRoot()
	if err != nil {
		t.Fatalf("findRepoRoot: %v", err)
	}
	for _, pkg := range exitGatePackages {
		rel := exitGateAllowlistFor(pkg)
		abs := filepath.Join(repoRoot, filepath.FromSlash(rel))
		if _, statErr := os.Stat(abs); statErr != nil {
			t.Errorf("exit-gate package %q: allowlist file %q not found: %v", pkg, rel, statErr)
		}
	}
}
