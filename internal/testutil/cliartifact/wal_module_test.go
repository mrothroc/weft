package cliartifact

import (
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/mod/modfile"
)

func TestWALModuleManifestUsesWorkspaceReplacements(t *testing.T) {
	root := t.TempDir()
	workspace := []byte("go 1.27.0\nreplace example.test/nested v0.3.0 => ./nested\n")
	if err := os.WriteFile(filepath.Join(root, "go.work"), workspace, 0600); err != nil {
		t.Fatal(err)
	}
	manifest := []byte("module example.test/root\n\ngo 1.27.0\nrequire example.test/nested v0.3.0\n")
	private, err := WALModuleManifest(root, manifest)
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := modfile.Parse("fixture.mod", private, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(parsed.Replace) != 1 {
		t.Fatalf("private replacements = %v, want one", parsed.Replace)
	}
	r := parsed.Replace[0]
	if r.Old.Path != "example.test/nested" || r.Old.Version != "v0.3.0" ||
		r.New.Version != "" || r.New.Path != filepath.ToSlash(filepath.Join(root, "nested")) {
		t.Fatalf("private replacement = %+v", r)
	}
}
