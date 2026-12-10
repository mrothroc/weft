package adhoclease_test

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"wefthq.dev/weft/core/plugin/transport"
	"wefthq.dev/weft/internal/daemon/adhoclease"
)

func TestAdhocReferenceFixtureDoesNotResolveHome(t *testing.T) {
	t.Setenv("HOME", "")
	t.Setenv("USERPROFILE", "")
	f := newFixture(t)
	if _, err := os.Stat(filepath.Join(f.config.IssuerDirectory, "witness.json")); err != nil {
		t.Fatal(err)
	}
}

func TestAdhocReferenceUnconfiguredDirectoryRefusesWithoutHomeWrites(t *testing.T) {
	f := newUnopenedFixture(t)
	home := t.TempDir()
	t.Setenv("HOME", home)
	f.config.IssuerDirectory = ""
	store, err := adhoclease.Open(t.Context(), f.config)
	if store != nil {
		if closeErr := store.Close(); closeErr != nil {
			t.Error(closeErr)
		}
	}
	var refusal *transport.ProtocolError
	if !errors.As(err, &refusal) || refusal.ErrorKind() != "adhoc_reference_bootstrap_required" {
		t.Errorf("unconfigured issuer did not refuse with typed configuration reason: %v", err)
	}
	entries, readErr := os.ReadDir(home)
	if readErr != nil || len(entries) != 0 {
		t.Fatalf("unconfigured authority wrote into HOME: %v %v", entries, readErr)
	}
}
