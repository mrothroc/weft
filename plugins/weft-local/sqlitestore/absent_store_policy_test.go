package sqlitestore

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

func TestNewAbsentStorePolicy(t *testing.T) {
	for _, name := range []string{"alternate", "canonical"} {
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			state := filepath.Join(root, ".weft")
			if err := os.Mkdir(state, 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(state, "config.json"), []byte("{}"), 0600); err != nil {
				t.Fatal(err)
			}
			canonical := filepath.Join(state, "sdlc.db")
			selected := canonical
			if name == "alternate" {
				selected = filepath.Join(root, "uncreated", "store.db")
			}
			s, err := New(selected, root, false)
			if s != nil {
				t.Cleanup(func() {
					if err := s.Close(); err != nil {
						t.Error(err)
					}
				})
			}
			if name == "alternate" {
				if s != nil || err == nil || !strings.Contains(err.Error(), selected) || !strings.Contains(err.Error(), canonical) {
					t.Errorf("expected nil store and refusal naming %q and %q, got %p, %v", selected, canonical, s, err)
				}
				for _, path := range []string{selected, selected + "-wal", selected + "-shm", selected + "-journal", filepath.Dir(selected), canonical} {
					if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
						t.Errorf("expected %q to stay absent, stat error = %v", path, err)
					}
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if _, err := os.Stat(canonical); err != nil {
				t.Errorf("canonical constructor did not create the store: %v", err)
			}
			rows, err := s.ListProjects(t.Context(), storage.ProjectFilter{})
			if err != nil || len(rows) != 0 {
				t.Errorf("new canonical store is not empty: %v, %v", rows, err)
			}
		})
	}
}
