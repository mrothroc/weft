package storepaths

import (
	"os"
	"path/filepath"
	"testing"
)

func TestIsProjectRoot(t *testing.T) {
	otherHome := t.TempDir()
	for _, tc := range []struct {
		name  string
		files []string
		home  bool
		want  bool
	}{
		{"marker", []string{"project-root"}, false, true},
		{"config", []string{"config.json"}, false, true},
		{"cloud-only", []string{"cloud.yaml", "daemon.db"}, false, true},
		{"stray-daemon-locks", []string{"daemon.db", "daemon.db-enrollment.lock", "daemon.db-enrollment.lock.anchor"}, false, true},
		{"process-only", []string{"process.yaml"}, false, true},
		{"empty", nil, false, false},
		{"empty-dir", []string{}, false, false},
		{"home-nonempty-no-marker", []string{"daemon.db"}, true, false},
		{"home-marker", []string{"project-root", "daemon.db"}, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			state := filepath.Join(root, DirName)
			if err := os.MkdirAll(state, 0700); err != nil {
				t.Fatal(err)
			}
			for _, name := range tc.files {
				if err := os.WriteFile(filepath.Join(state, name), []byte("x"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			home := otherHome
			if tc.home {
				home = root
			}
			if got := IsProjectRoot(root, home); got != tc.want {
				t.Fatalf("IsProjectRoot(%q, home=%q) = %v, want %v", root, home, got, tc.want)
			}
		})
	}
}

func TestIsProjectRootRefusesSymlinkedState(t *testing.T) {
	root := t.TempDir()
	real := t.TempDir()
	if err := os.WriteFile(filepath.Join(real, ProjectMarkerFileName), nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(real, filepath.Join(root, DirName)); err != nil {
		t.Fatal(err)
	}
	if IsProjectRoot(root, "") {
		t.Fatal("a symlinked .weft must not mark a project")
	}
}

func TestIsProjectRootRefusesMissingState(t *testing.T) {
	if IsProjectRoot(t.TempDir(), "") {
		t.Fatal("a directory without .weft must not mark a project")
	}
}
