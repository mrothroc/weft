package weftlocal

import (
	"os"
	"path/filepath"
	"testing"
)

func TestInterchangeProtectedDestination(t *testing.T) {
	p := testPlugin(t)
	root := t.TempDir()
	target := filepath.Join(root, "daemon.db")
	before := []byte("SQLite format 3\x00retained")
	if err := os.WriteFile(target, before, 0600); err != nil {
		t.Fatal(err)
	}
	alias := filepath.Join(root, "export.json")
	if err := os.Symlink(target, alias); err != nil {
		t.Fatal(err)
	}
	missing := filepath.Join(root, "quest.db")
	if _, err := p.HandleRequest(t.Context(), "export", mustMarshal(t, map[string]any{"action": "export", "output": missing})); err == nil {
		t.Fatal("missing protected target admitted")
	}
	if _, err := os.Stat(missing); !os.IsNotExist(err) {
		t.Fatal("refusal created output parent", err)
	}
	for _, path := range []string{target, alias} {
		_, err := p.HandleRequest(t.Context(), "export", mustMarshal(t, map[string]any{"action": "export", "output": path}))
		if err == nil {
			t.Fatal("export accepted protected destination", path)
		}
		after, e := os.ReadFile(target)
		if e != nil || string(after) != string(before) {
			t.Fatal("export changed protected store", e)
		}
	}
}
