package admissionstore

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"wefthq.dev/weft/internal/worker/runtimepath"
)

func TestAdhocConfigUsesExplicitAuthorityInputs(t *testing.T) {
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	input := runtimepath.Inputs{RuntimeDir: filepath.Join(base, "runtime"), AuthorityDir: filepath.Join(base, "authority"), Home: base, TempDir: base}
	layout, err := input.Layout()
	if err != nil {
		t.Fatal(err)
	}
	journal := New(filepath.Join(t.TempDir(), "daemon.db"))
	if err := journal.Initialize(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Setenv(runtimepath.AuthorityEnv, "invalid-relative")
	cfg, err := journal.AdhocConfig(t.Context(), layout, input)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Layout != layout || !strings.HasPrefix(cfg.IssuerDirectory, input.AuthorityDir+string(filepath.Separator)) {
		t.Fatalf("explicit authority was not used: %+v", cfg)
	}
}

func TestExistingAdhocConfigDoesNotCreateExplicitAuthority(t *testing.T) {
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	input := runtimepath.Inputs{RuntimeDir: filepath.Join(base, "runtime"), AuthorityDir: filepath.Join(base, "authority"), Home: base, TempDir: base}
	layout, err := input.Layout()
	if err != nil {
		t.Fatal(err)
	}
	journal := New(filepath.Join(t.TempDir(), "daemon.db"))
	if err := journal.Initialize(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Setenv(runtimepath.AuthorityEnv, t.TempDir())
	if _, err := journal.ExistingAdhocConfig(t.Context(), layout, input); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("existing mode fell back/created: %v", err)
	}
	if _, err := os.Stat(input.AuthorityDir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("authority created: %v", err)
	}
}
