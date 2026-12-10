package admissionstore

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"wefthq.dev/weft/internal/daemon/adhoclease"
	"wefthq.dev/weft/internal/testutil/runtimeenv"
	"wefthq.dev/weft/internal/worker/runtimepath"
)

func TestAdhocComposedAuthorityUsesIsolatedStateHome(t *testing.T) {
	if os.Getenv(runtimeenv.MarkerEnv) != "1" {
		t.Fatal("authority fixture lacks isolated TestMain")
	}
	journal := New(filepath.Join(t.TempDir(), "daemon.db"))
	if err := journal.Initialize(t.Context()); err != nil {
		t.Fatal(err)
	}
	layout, err := runtimepath.Current()
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := journal.AdhocConfig(t.Context(), layout, runtimepath.Capture())
	if err != nil {
		t.Fatal(err)
	}
	home, err := filepath.EvalSymlinks(os.Getenv("HOME"))
	if err != nil {
		t.Fatal(err)
	}
	relative, err := filepath.Rel(home, cfg.IssuerDirectory)
	if err != nil || relative == ".." || strings.HasPrefix(relative, ".."+string(os.PathSeparator)) {
		t.Fatalf("authority escaped isolated home: %s %v", cfg.IssuerDirectory, err)
	}
	if strings.HasPrefix(cfg.IssuerDirectory, layout.Root+string(os.PathSeparator)) {
		t.Fatal("witness is inside disposable runtime")
	}
	authority, err := adhoclease.Open(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := authority.Close(); err != nil {
			t.Error(err)
		}
	})
	if _, err := authority.ReferenceBootstrap(t.Context(), "fixture"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(cfg.IssuerDirectory, "witness.json")); err != nil {
		t.Fatal(err)
	}
}
