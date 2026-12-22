package adhoclease_test

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"wefthq.dev/weft/internal/daemon/adhoclease"
	"wefthq.dev/weft/internal/worker/runtimepath"
)

// TestEffectRootMismatchNamesRootsAndRemedy pins the refusal an operator sees
// after changing WEFT_RUNTIME_DIR: the typed reason, both physical effect
// roots, and the pinned runtime root to select. The refusal happens before any
// claim, while reopening with the pinned root remains admitted.
func TestEffectRootMismatchNamesRootsAndRemedy(t *testing.T) {
	f := newFixture(t)
	pinnedLock, err := filepath.EvalSymlinks(f.config.Layout.AdhocEffectLocks())
	if err != nil {
		t.Fatal(err)
	}
	otherRoot := filepath.Join(t.TempDir(), "other-runtime")
	if err := os.Mkdir(otherRoot, 0700); err != nil {
		t.Fatal(err)
	}
	otherLayout, err := runtimepath.Resolve(otherRoot, "")
	if err != nil {
		t.Fatal(err)
	}
	cfg := f.config
	cfg.Layout = otherLayout
	other, openErr := adhoclease.Open(t.Context(), cfg)
	if openErr == nil {
		_ = other.Close()
		t.Fatal("opening a store pinned to another effect root was admitted")
	}
	otherLock, err := filepath.EvalSymlinks(otherLayout.AdhocEffectLocks())
	if err != nil {
		t.Fatal(err)
	}
	var reason interface{ ReasonCode() string }
	if !errors.As(openErr, &reason) || reason.ReasonCode() != "adhoc_effect_root_mismatch" {
		t.Fatalf("mismatch is not a typed refusal: %v", openErr)
	}
	pinnedRuntime := filepath.Dir(pinnedLock)
	for _, want := range []string{pinnedLock, otherLock, pinnedRuntime, "WEFT_RUNTIME_DIR"} {
		if !strings.Contains(openErr.Error(), want) {
			t.Errorf("refusal %q does not name %q", openErr, want)
		}
	}
	var claims int
	if err := f.db.QueryRow(`SELECT (SELECT count(*) FROM adhoc_grants)+(SELECT count(*) FROM adhoc_task_bindings)+(SELECT count(*) FROM adhoc_issued_references)`).Scan(&claims); err != nil {
		t.Fatal(err)
	}
	if claims != 0 {
		t.Fatalf("mismatched open created %d claims or references", claims)
	}

	reopened, err := adhoclease.Open(t.Context(), f.config)
	if err != nil {
		t.Fatalf("matching effect root was refused: %v", err)
	}
	if err := reopened.Close(); err != nil {
		t.Error(err)
	}
	if g := f.grant(t); g.Run.RunID == "" {
		t.Fatal("matching root did not admit a claim")
	}
}
