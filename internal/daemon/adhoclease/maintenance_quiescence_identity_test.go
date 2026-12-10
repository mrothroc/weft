//go:build darwin || linux

package adhoclease_test

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"wefthq.dev/weft/internal/daemon/maintenance/m0inventory"
)

func TestMaintenanceQuiescenceDirectoryReplacementDrift(t *testing.T) {
	f := newFixture(t)
	before := observeClear(t, f)
	directory := f.config.IssuerDirectory
	retired := directory + "-retained"
	if err := os.Rename(directory, retired); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(directory, 0700); err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(retired)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		// Preserve leaf identities and witness bytes. Only the verified directory
		// identity changes, so a content-only checkpoint cannot detect replacement.
		if err := os.Link(filepath.Join(retired, entry.Name()), filepath.Join(directory, entry.Name())); err != nil {
			t.Fatal(err)
		}
	}
	called := false
	err = m0inventory.WithQuiescence(t.Context(), f.config, before, func(string) error { called = true; return nil })
	var refusal *m0inventory.SourceRefusal
	if called || !errors.As(err, &refusal) || refusal.Kind != "maintenance_source_drift" {
		t.Fatal("replaced authority directory accepted against old checkpoint", err)
	}
}
