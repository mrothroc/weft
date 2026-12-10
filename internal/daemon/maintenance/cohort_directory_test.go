package maintenance

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestM0RegistryRejectsUncleanPathsBeforeEffects(t *testing.T) {
	for _, kind := range []string{"parent", "dot", "trailing-separator", "relative"} {
		t.Run(kind, func(t *testing.T) {
			base := t.TempDir()
			path := filepath.Join(base, "control")
			switch kind {
			case "parent":
				path += string(filepath.Separator) + ".." + string(filepath.Separator) + "outside"
			case "dot":
				path += string(filepath.Separator) + "." + string(filepath.Separator) + "child"
			case "trailing-separator":
				path += string(filepath.Separator)
			case "relative":
				path = "relative-control"
			}
			registry, err := NewRegistry(path)
			var refusal *Refusal
			if registry != nil || !errors.As(err, &refusal) {
				t.Fatalf("unclean directory accepted: registry=%v error=%v", registry, err)
			}
			entries, err := os.ReadDir(base)
			if err != nil || len(entries) != 0 {
				t.Fatalf("refused directory created state: %v %v", entries, err)
			}
		})
	}
}

func TestM0RegistryRootedCreationAndPrivateReopen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "parent", "control")
	for range 2 {
		registry, err := NewRegistry(path)
		if err != nil || registry.directory != path {
			t.Fatalf("create/reopen: %v %v", registry, err)
		}
		info, err := os.Lstat(path)
		if err != nil || !info.IsDir() || info.Mode().Perm() != 0700 {
			t.Fatalf("private directory: %v %v", info, err)
		}
	}
	if err := os.Chmod(path, 0755); err != nil {
		t.Fatal(err)
	}
	_, err := NewRegistry(path)
	requireCohortRefusal(t, err)
}
