//go:build darwin || linux

package adhoclease_test

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"wefthq.dev/weft/internal/sqliteguard"

	"wefthq.dev/weft/internal/daemon/maintenance/m0inventory"
)

func TestM0BoundAdhocObservationRefusesDrift(t *testing.T) {
	f := newFixture(t)
	var digest string
	if err := m0inventory.WithQuiescence(t.Context(), f.config, "", func(value string) error { digest = value; return nil }); err != nil {
		t.Fatal(err)
	}
	// Malformed checkpoints are refused before the native source is opened.
	called := false
	err := m0inventory.WithQuiescence(t.Context(), f.config, "bad", func(string) error { called = true; return nil })
	var refusal *m0inventory.SourceRefusal
	if called || !errors.As(err, &refusal) || refusal.Kind != "maintenance_prerequisite_unresolved" {
		t.Fatalf("invalid binding reached native observation: %v", err)
	}
	if err := f.store.RotateReferenceIssuer(t.Context()); err != nil {
		t.Fatal(err)
	}
	err = m0inventory.WithQuiescence(t.Context(), f.config, digest, func(string) error { called = true; return nil })
	if called || !errors.As(err, &refusal) || refusal.Kind != "maintenance_source_drift" {
		t.Fatal("stale observation accepted", err)
	}
}

func TestM0AdhocObservationBindingIdentityAndAbsence(t *testing.T) {
	f := newFixture(t)
	var digest string
	if err := m0inventory.WithQuiescence(t.Context(), f.config, "", func(value string) error { digest = value; return nil }); err != nil {
		t.Fatal(err)
	}
	identity, err := sqliteguard.FileIdentity(f.config.Path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = m0inventory.BindQuiescence(f.config, "foreign-file", digest); err == nil {
		t.Fatal("foreign source identity accepted")
	}
	binding, err := m0inventory.BindQuiescence(f.config, identity, digest)
	if err != nil {
		t.Fatal(err)
	}
	called := false
	if err = binding.With(t.Context(), func(string) error { called = true; return nil }); err != nil || !called {
		t.Fatal("fresh observation refused", err)
	}
	if err = f.store.RotateReferenceIssuer(t.Context()); err != nil {
		t.Fatal(err)
	}
	called = false
	var refusal *m0inventory.SourceRefusal
	err = binding.With(t.Context(), func(string) error { called = true; return nil })
	if called || !errors.As(err, &refusal) || refusal.Kind != "maintenance_source_drift" {
		t.Fatal("bound checkpoint reused after native change", err)
	}
	missing := f.config
	missing.Path = filepath.Join(t.TempDir(), "absent.db")
	if _, err = m0inventory.BindQuiescence(missing, identity, digest); !errors.As(err, &refusal) || refusal.Kind != "maintenance_prerequisite_unresolved" {
		t.Fatal("missing owner not refused", err)
	}
	if _, err = os.Stat(missing.Path); !os.IsNotExist(err) {
		t.Fatal("binding created missing owner", err)
	}
}
