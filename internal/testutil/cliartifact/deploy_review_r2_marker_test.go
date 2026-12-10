package cliartifact

import (
	"os"
	"path/filepath"
	"testing"
)

func TestRecoverGoOwnerObservesCapturedMarker(t *testing.T) {
	realGo, err := capturedRealGoPath(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	selected, err := selectGo(realGo)
	if err != nil {
		t.Fatal(err)
	}
	directory, err := os.MkdirTemp(t.TempDir(), "private-shim-")
	if err != nil {
		t.Fatal(err)
	}
	root, err := os.OpenRoot(directory)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = root.Close() }()
	const ownerSHA = "fixture-owner"
	if err := writeGoOwnerBinding(root, selected, ownerSHA); err != nil {
		t.Fatal(err)
	}
	if err := root.WriteFile("observe-depth", []byte("1"), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv(goRecursionEnv, ownerSHA+":8")
	inputs := goOwnerInputs{self: filepath.Join(root.Name(), executableName("go")), ownerSHA: ownerSHA, marker: "supplied-foreign-owner:2"}
	if _, _, _, shim, err := recoverGoOwnerFrom(inputs); err != nil || !shim {
		t.Fatalf("recover captured shim: shim=%v err=%v", shim, err)
	}
	depth, err := root.ReadFile("depth")
	if err != nil {
		t.Fatal(err)
	}
	if string(depth) != "1" {
		t.Fatalf("captured marker ignored: observed depth %q, want 1", depth)
	}
}
