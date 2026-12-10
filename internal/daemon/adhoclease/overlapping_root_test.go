package adhoclease_test

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"wefthq.dev/weft/core/plugin/transport"
	"wefthq.dev/weft/internal/daemon/adhoclease"
	"wefthq.dev/weft/internal/daemon/dispatch/admissionstore"
	"wefthq.dev/weft/internal/worker/runtimepath"
)

func TestAdhocReferenceOverlappingDefaultNeedsIndependentRoot(t *testing.T) {
	f := newUnopenedFixture(t)
	home := filepath.Dir(f.config.Path)
	inputs := runtimepath.Inputs{Home: home, TempDir: filepath.Dir(home)}
	// The overlapping default authority root is refused when the configuration is
	// composed. The old expectation that AdhocConfig succeeded and Open refused
	// encoded a symlink miss: the canonical issuer root was compared against the
	// non-canonical project path, so macOS (where t.TempDir() is symlinked) let
	// the overlap through.
	_, err := admissionstore.New(f.config.Path).AdhocConfig(t.Context(), f.config.Layout, inputs)
	var protocol *transport.ProtocolError
	if !errors.As(err, &protocol) || protocol.ErrorKind() != "adhoc_reference_bootstrap_required" {
		t.Fatalf("overlap did not give configuration refusal: %v", err)
	}
	defaultRoot, err := inputs.CandidateAuthorityRoot()
	if err != nil {
		t.Fatal(err)
	}
	// No issuer directory can exist when its default authority root was never
	// allocated.
	if _, err = os.Stat(defaultRoot); !os.IsNotExist(err) {
		t.Fatalf("refused overlap allocated issuer authority root: %v", err)
	}
	inputs.AuthorityDir = filepath.Join(t.TempDir(), "independent-authorities")
	cfg, err := admissionstore.New(f.config.Path).AdhocConfig(t.Context(), f.config.Layout, inputs)
	if err != nil {
		t.Fatal(err)
	}
	f.store, err = adhoclease.Open(t.Context(), cfg)
	if err != nil {
		t.Fatal("explicit independent root did not restore availability:", err)
	}
	grant := f.grant(t)
	if err = f.store.Fence(t.Context(), grant); err != nil {
		t.Fatal(err)
	}
}
