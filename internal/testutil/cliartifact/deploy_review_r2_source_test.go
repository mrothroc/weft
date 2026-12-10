package cliartifact

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const r2SourceGit = `package main
import("fmt";"os";"strings")
func main(){
 switch strings.Join(os.Args[5:]," ") {
 case "rev-parse --absolute-git-dir", "rev-parse --git-common-dir": fmt.Print(os.Getenv("R2_GIT_DIR_OUTPUT"))
 case "config --path --get core.excludesFile": fmt.Print(os.Getenv("R2_EXCLUDES_OUTPUT"))
 }
}
`

func TestCaptureSourceSnapshotLineEndings(t *testing.T) {
	owner, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = owner.Close() }()
	if err := owner.WriteFile("git.go", []byte(r2SourceGit), 0600); err != nil {
		t.Fatal(err)
	}
	program := filepath.Join(owner.Name(), executableName("git"))
	cmd := OwnedGoCommand(t, t.Context(), "build", "-o", program, filepath.Join(owner.Name(), "git.go"))
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build SourceGit fixture: %v\n%s", err, out)
	}
	sha, err := fileDigest(program)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, dirSuffix, excludesSuffix string
		invalid                         bool
	}{
		{"lf", "\n", "\n", false},
		{"crlf-directories", "\r\n", "\n", false},
		{"crlf-excludes", "\n", "\r\n", false},
		{"extra-cr-directory", "\r\r\n", "\n", true},
		{"extra-lf-directory", "\n\n", "\n", true},
		{"two-endings-directory", "\n\r\n", "\n", true},
		{"bare-cr-directory", "\r", "\n", true},
		{"extra-cr-excludes", "\n", "\r\r\n", true},
		{"extra-lf-excludes", "\n", "\n\n", true},
		{"two-endings-excludes", "\n", "\n\r\n", true},
		{"bare-cr-excludes", "\n", "\r", true},
		{"embedded-cr-excludes", "\n", "\rmid\n", true},
		{"space-directory", " \r\n", "\n", true},
		{"space-excludes", "\n", " \r\n", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			dir := filepath.Join(root, ".git")
			excludes := filepath.Join(root, "global-excludes")
			env := replaceEnv(os.Environ(), "R2_GIT_DIR_OUTPUT", dir+tc.dirSuffix)
			env = replaceEnv(env, "R2_EXCLUDES_OUTPUT", excludes+tc.excludesSuffix)
			home, err := os.MkdirTemp(t.TempDir(), "source-home-")
			if err != nil {
				t.Fatal(err)
			}
			git := sourceGit{Path: program, SHA: sha, Home: home, Environment: env}
			snapshot, err := captureSourceSnapshot(BuildContext{Root: root, SourceGit: git})
			if tc.invalid {
				if err == nil {
					t.Fatal("malformed binding was accepted")
				}
				return
			}
			if err != nil {
				t.Fatalf("valid line ending refused: %v", err)
			}
			for _, path := range []string{filepath.Join(dir, "HEAD"), excludes} {
				if _, ok := snapshot.Paths[path]; !ok {
					t.Errorf("binding absent: %q", path)
				}
			}
			for path := range snapshot.Paths {
				if strings.ContainsAny(path, "\r\n") {
					t.Errorf("line ending retained in path %q", path)
				}
			}
		})
	}
}
