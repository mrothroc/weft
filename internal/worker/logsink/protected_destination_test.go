package logsink

import (
	"os"
	"path/filepath"
	"testing"
)

func TestHeadlessLogProtectedDestination(t *testing.T) {
	for _, suffix := range []string{"", ".1", GenerationSuffix, CrashSuffix} {
		t.Run("sibling"+suffix, func(t *testing.T) {
			root := t.TempDir()
			store := filepath.Join(root, "daemon.db")
			before := []byte("SQLite format 3\x00retained")
			if err := os.WriteFile(store, before, 0600); err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(root, "worker.log")
			if err := os.Symlink(store, path+suffix); err != nil {
				t.Fatal(err)
			}
			s, err := Open(path, Options{MaxBackups: 1})
			if s != nil {
				_ = s.Close()
			}
			if err == nil {
				t.Fatal("protected log target admitted")
			}
			after, e := os.ReadFile(store)
			if e != nil || string(after) != string(before) {
				t.Fatal("target changed", e)
			}
			if suffix != "" {
				if _, e = os.Lstat(path); !os.IsNotExist(e) {
					t.Fatal("refusal left base file", e)
				}
			}
		})
	}
}
