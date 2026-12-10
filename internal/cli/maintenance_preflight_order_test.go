package cli

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"testing"

	"wefthq.dev/weft/internal/daemon/maintenance"
	"wefthq.dev/weft/internal/worker/runtimepath"
)

// This test precedes the refusal test in the generated Go test inventory. Its
// finished lease legitimately leaves a shared journal behind for later tests.
func TestM0SharedJournalPrecedesRuntimePreflight(t *testing.T) {
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	layout, err := runtimepath.Resolve("", home)
	if err != nil {
		t.Fatal(err)
	}
	registry, err := maintenance.NewRegistry(filepath.Join(layout.Root, "maintenance"))
	if err != nil {
		t.Fatal(err)
	}
	lease, err := registry.Enroll(t.Context(), maintenance.Interest{Root: t.TempDir()}, "preceding-test", false, "")
	if err != nil {
		t.Fatal(err)
	}
	if err := lease.CloseIntake(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := lease.Wait(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Log("shared journal exists before the refusal test")
}

// Fingerprint stable metadata and bytes. Read access times are intentionally not
// evidence of writes; existing shared journals need not be absent.
func maintenanceJournalEvidence(t *testing.T, directory string) string {
	t.Helper()
	root, err := os.OpenRoot(directory)
	if errors.Is(err, os.ErrNotExist) {
		return "absent"
	}
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = root.Close() }()
	digest := sha256.New()
	err = fs.WalkDir(root.FS(), ".", func(path string, _ fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := root.Lstat(path)
		if err != nil {
			return err
		}
		_, _ = fmt.Fprintf(digest, "%q %d %d %d\n", path, info.Mode(), info.Size(), info.ModTime().UnixNano())
		if info.Mode().IsRegular() {
			data, err := root.ReadFile(path)
			if err != nil {
				return err
			}
			_, _ = digest.Write(data)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return fmt.Sprintf("%x", digest.Sum(nil))
}
