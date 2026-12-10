package cli

import (
	"os"
	"path/filepath"
	"testing"
	"wefthq.dev/weft/internal/worker/logsink"
)

func TestCaptureReceiptProtectedDestination(t *testing.T) {
	for _, suffix := range []string{logsink.CaptureReceiptSuffix, logsink.CaptureReceiptSuffix + ".tmp"} {
		t.Run(suffix, func(t *testing.T) {
			root := t.TempDir()
			path := filepath.Join(root, "worker.log")
			target := filepath.Join(root, "daemon.db")
			before := []byte("SQLite format 3\x00retained")
			if err := os.WriteFile(target, before, 0600); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(target, path+suffix); err != nil {
				t.Fatal(err)
			}
			if err := writeCaptureReceipt(path, captureReceipt{}); err == nil {
				t.Fatal("receipt accepted protected target")
			}
			after, err := os.ReadFile(target)
			if err != nil || string(after) != string(before) {
				t.Fatal("receipt changed store", err)
			}
		})
	}
}
