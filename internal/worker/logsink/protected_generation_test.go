package logsink

import (
	"os"
	"path/filepath"
	"testing"
	"wefthq.dev/weft/internal/redaction"
)

func TestCaptureGenerationProtectedDestination(t *testing.T) {
	for _, role := range []string{"ordinary", "crash"} {
		for _, suffix := range []string{GenerationSuffix, GenerationSuffix + ".tmp"} {
			t.Run(role+suffix, func(t *testing.T) {
				root := t.TempDir()
				path := filepath.Join(root, "worker.log")
				if role == "crash" {
					path = CrashPath(path)
				}
				target := filepath.Join(root, "daemon.db")
				before := []byte("SQLite format 3\x00retained")
				if err := os.WriteFile(target, before, 0600); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(target, path+suffix); err != nil {
					t.Fatal(err)
				}
				file, err := OpenCaptureFile(path, role, &redaction.Inventory{}, nil, nil, 1)
				if file != nil {
					_ = file.Close()
				}
				if err == nil {
					t.Fatal("capture admitted protected sidecar")
				}
				if _, err = os.Lstat(path); !os.IsNotExist(err) {
					t.Fatal("capture refusal wrote a generation header", err)
				}
				after, err := os.ReadFile(target)
				if err != nil || string(after) != string(before) {
					t.Fatal("capture changed protected target", err)
				}
			})
		}
	}
}
func TestLogRotationProtectedDestination(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "worker.log")
	target := filepath.Join(root, "daemon.db")
	sink, err := Open(path, Options{MaxBackups: 1})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = sink.Close() }()
	before := []byte("SQLite format 3\x00retained")
	if err = os.WriteFile(target, before, 0600); err != nil {
		t.Fatal(err)
	}
	if err = os.Symlink(target, backupPath(path, 1)); err != nil {
		t.Fatal(err)
	}
	if err = sink.rotate(); err == nil {
		t.Fatal("rotation replaced a protected sibling")
	}
	info, err := os.Lstat(backupPath(path, 1))
	if err != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Fatal("rotation refusal removed sibling", err)
	}
	after, err := os.ReadFile(target)
	if err != nil || string(after) != string(before) {
		t.Fatal("rotation changed protected target", err)
	}
}
