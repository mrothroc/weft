package docregions

import (
	"crypto/sha256"
	"os"
	"path/filepath"
	"testing"
)

func TestDocRegionProtectedDestination(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "daemon.db")
	data := []byte("original")
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	alias := filepath.Join(root, "document.md")
	if err := os.Symlink(path, alias); err != nil {
		t.Fatal(err)
	}
	for _, target := range []string{path, alias} {
		d := &document{Path: target, WritePath: target, Data: data, Mode: 0600, Hash: sha256.Sum256(data)}
		changed, failure := commitUpdates([]documentUpdate{{doc: d, data: []byte("changed")}}, nil)
		if failure == nil || len(changed) != 0 {
			t.Fatal("protected doc target admitted")
		}
		after, err := os.ReadFile(path)
		if err != nil || string(after) != string(data) {
			t.Fatal("target changed", err)
		}
	}
}
