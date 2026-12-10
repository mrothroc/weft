package main

import (
	"os"
	"path/filepath"
	"testing"
)

// TestSyncInterchangeNeutralityGuarded pins the invariant that the
// OSS-bound interchange FORMAT (pkg/syncinterchange, vendorable by
// storage plugins) is covered by the purity hard gate. It must stay
// domain-neutral: importing a plugin implementation package would break both
// core neutrality and plugin vendorability. The membership assertion guards the
// scan set itself (so a future edit cannot silently drop the package), and the
// fixture lint proves the plugin-import rule actually fires on it.
func TestSyncInterchangeNeutralityGuarded(t *testing.T) {
	const pkg = "pkg/syncinterchange"

	if !contains(hardGateDirsForTest(t), pkg) {
		t.Fatalf("%s must be in the hard-gate scan scope so the purity hard gate keeps the cloud-vendored interchange format domain-neutral", pkg)
	}

	src := `package syncinterchange

import _ "wefthq.dev/weft/plugins/weft-local/internal/model"
`
	dir := writeTempFile(t, "format.go", src)
	got, err := lint(dir)
	if err != nil {
		t.Fatalf("lint: %v", err)
	}
	if len(got) != 1 || got[0].kind != "forbidden-plugin-import" {
		t.Fatalf("expected exactly 1 forbidden-plugin-import violation for a plugin import in %s, got %d: %+v", pkg, len(got), got)
	}
}

func TestWorkspaceBindingNeutralityGuarded(t *testing.T) {
	const pkg = "internal/workspacebinding"
	if !contains(hardGateDirsForTest(t), pkg) {
		t.Fatal("internal/workspacebinding missing from the hard-gate scan scope")
	}
	if !isHardFailNoExemptionFile(pkg + "/bindings.go") {
		t.Fatal("workspace binding must not allow domain import exemptions")
	}
}

func TestWorkspaceBindingDefaultScan(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "internal", "workspacebinding")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	const src = `package workspacebinding
// purity-allow:plugin-import:fixture must not exempt this neutral package
import _ "wefthq.dev/weft/plugins/weft-local/storage"
`
	if err := os.WriteFile(filepath.Join(dir, "fixture.go"), []byte(src), 0600); err != nil {
		t.Fatal(err)
	}
	writeScopeFixture(t, root, "internal/workspacebinding\n")
	dirs := scanDirsFrom(scopeHardGate, mustLoadHostScanDirs(t, root))
	for _, enforce := range []bool{true, false} {
		got, err := scanDirectories(root, dirs, newAllowlistIndex(), enforce)
		if err != nil {
			t.Fatal(err)
		}
		found := false
		for _, v := range got {
			if v.kind == "forbidden-domain-import" && !v.allowlisted {
				found = true
			}
		}
		if !found {
			t.Fatalf("default scan missed workspace binding plugin import (enforce=%v): %+v", enforce, got)
		}
	}
}
