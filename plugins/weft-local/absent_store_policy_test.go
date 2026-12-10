package weftlocal

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestPluginNewAbsentStorePolicy(t *testing.T) {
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
			p, err := New(selected, WithProjectRoot(root))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if err := p.Close(); err != nil {
					t.Error(err)
				}
			})
			raw, err := p.HandleRequest(t.Context(), "projects", json.RawMessage(`{"action":"list"}`))
			if name == "alternate" {
				if err == nil || !strings.Contains(err.Error(), selected) || !strings.Contains(err.Error(), canonical) {
					t.Errorf("expected refusal naming %q and %q, got %v", selected, canonical, err)
				}
				if _, err := os.Lstat(filepath.Dir(selected)); !errors.Is(err, os.ErrNotExist) {
					t.Errorf("alternate parent materialized: %v", err)
				}
				if _, err := os.Lstat(canonical); !errors.Is(err, os.ErrNotExist) {
					t.Errorf("alternate read materialized the canonical store: %v", err)
				}
			} else if err != nil || !strings.Contains(string(raw), "weft projects create") ||
				!strings.Contains(string(raw), `"items":[]`) {
				t.Errorf("expected canonical empty catalog with guidance, got %s, %v", raw, err)
			}
			for _, path := range []string{selected, selected + "-wal", selected + "-shm", selected + "-journal"} {
				if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
					t.Errorf("read materialized %q: %v", path, err)
				}
			}
		})
	}
}
