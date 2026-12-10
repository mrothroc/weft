//go:build unix

package cliartifact

import (
	"os"
	"path/filepath"
	"testing"
)

// The child starts with poisoned PATH and no realGoEnv. Its own verified sibling
// binding must therefore authenticate composition before any lookup can see the
// guardian. This is the existing R8 record protocol, not another resolver. The
// byte-identical guarded test executable is named go so recoverGoOwnerFrom reads
// this record; s.program still uses the original captured owner shim.
func bBindProbe(t *testing.T, a bAdmission, c BuildContext) bAdmission {
	t.Helper()
	dir := t.TempDir()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = root.Close() }()
	raw, err := bReadFixture(a.Binary)
	if err != nil {
		t.Fatal(err)
	}
	if bytesDigest(raw) != a.ExpectedBinary {
		t.Fatal("probe changed before binding")
	}
	if err := root.WriteFile("go", raw, 0700); err != nil {
		t.Fatal(err)
	}
	selected, err := fixedGo(c.Go, c.BuildEnvironment["GOROOT"], c.GoSHA)
	if err != nil {
		t.Fatal(err)
	}
	if err := writeGoOwnerBinding(root, selected, a.ExpectedBinary); err != nil {
		t.Fatal(err)
	}
	a.Binary = filepath.Join(dir, "go")
	if err := a.check(true); err != nil {
		t.Fatal(err)
	}
	return a
}
