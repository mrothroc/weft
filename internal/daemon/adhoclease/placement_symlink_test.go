package adhoclease_test

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"wefthq.dev/weft/core/plugin/transport"
	"wefthq.dev/weft/internal/daemon/adhoclease"
	"wefthq.dev/weft/internal/daemon/dispatch/admissionstore"
	"wefthq.dev/weft/internal/worker/runtimepath"
)

func stampPlacementJournal(t *testing.T, path string) {
	t.Helper()
	journal := admissionstore.New(path)
	record, _, err := journal.Resolve(t.Context(), admissionstore.Candidate{
		Scope:         "host",
		Kind:          "enqueue",
		Key:           "key",
		Digest:        "digest",
		Placement:     "adhoc",
		FrozenRequest: []byte(`{"prompt":"fixture"}`),
	}, func() string { return "fixture-run" })
	if err != nil {
		t.Fatalf("stamp placement journal resolve: %v", err)
	}
	if _, err = journal.Stamp(t.Context(), record, time.Now().UTC()); err != nil {
		t.Fatalf("stamp placement journal stamp: %v", err)
	}
}

func isPlacementConflict(err error) bool {
	var protocol *transport.ProtocolError
	return errors.As(err, &protocol) && protocol.ErrorKind() == "adhoc_reference_bootstrap_required"
}

func assertPlacementConflict(t *testing.T, err error) {
	t.Helper()
	if !isPlacementConflict(err) {
		t.Fatalf("expected CONFLICT adhoc_reference_bootstrap_required, got %v", err)
	}
}

// TestValidateIssuerPlacementRefusesSymlinkedProjectOverlap proves a project
// reached through a symlink cannot hide an authority root that is physically
// inside its canonical tree. Before the canonical comparison, the as-given
// project name made filepath.Rel report "outside" and admission succeeded.
func TestValidateIssuerPlacementRefusesSymlinkedProjectOverlap(t *testing.T) {
	base := t.TempDir()
	realProject := filepath.Join(base, "real-project")
	if err := os.Mkdir(realProject, 0o700); err != nil {
		t.Fatal(err)
	}
	linkProject := filepath.Join(base, "linked-project")
	if err := os.Symlink(realProject, linkProject); err != nil {
		t.Fatal(err)
	}

	overlap := adhoclease.Config{
		Path:            filepath.Join(linkProject, "daemon.db"),
		Layout:          runtimepath.Layout{Root: filepath.Join(linkProject, "runtime")},
		IssuerDirectory: filepath.Join(realProject, ".weft", "adhoc-authorities", "issuer"),
	}
	assertPlacementConflict(t, adhoclease.ValidateIssuerPlacement(overlap))

	// The same overlap through the default authority resolver and AdhocConfig.
	journalPath := filepath.Join(linkProject, "daemon.db")
	stampPlacementJournal(t, journalPath)
	runtimeRoot := filepath.Join(linkProject, "runtime")
	if err := os.Mkdir(runtimeRoot, 0o700); err != nil {
		t.Fatal(err)
	}
	layout, err := runtimepath.Resolve(runtimeRoot, "")
	if err != nil {
		t.Fatal(err)
	}
	inputs := runtimepath.Inputs{Home: linkProject, TempDir: base}
	if _, err = admissionstore.New(journalPath).AdhocConfig(t.Context(), layout, inputs); !isPlacementConflict(err) {
		t.Fatalf("AdhocConfig did not refuse symlinked project overlap: %v", err)
	}
}

// TestValidateIssuerPlacementNearestExistingAncestor covers a runtime root that
// does not exist yet behind a symlinked parent. Before the canonical comparison,
// the missing tail kept the as-given (non-physical) path and hid the overlap,
// while a genuinely independent authority root remained allowed.
func TestValidateIssuerPlacementNearestExistingAncestor(t *testing.T) {
	base := t.TempDir()
	realBase := filepath.Join(base, "real")
	if err := os.Mkdir(realBase, 0o700); err != nil {
		t.Fatal(err)
	}
	linkBase := filepath.Join(base, "link")
	if err := os.Symlink(realBase, linkBase); err != nil {
		t.Fatal(err)
	}
	project := filepath.Join(base, "project")
	if err := os.Mkdir(project, 0o700); err != nil {
		t.Fatal(err)
	}

	missingRuntime := filepath.Join(linkBase, "missing-runtime")
	overlap := adhoclease.Config{
		Path:            filepath.Join(project, "daemon.db"),
		Layout:          runtimepath.Layout{Root: missingRuntime},
		IssuerDirectory: filepath.Join(realBase, "missing-runtime", "authorities", "issuer"),
	}
	assertPlacementConflict(t, adhoclease.ValidateIssuerPlacement(overlap))

	allowed := adhoclease.Config{
		Path:            filepath.Join(project, "daemon.db"),
		Layout:          runtimepath.Layout{Root: missingRuntime},
		IssuerDirectory: filepath.Join(realBase, "independent-authorities", "issuer"),
	}
	if err := adhoclease.ValidateIssuerPlacement(allowed); err != nil {
		t.Fatalf("non-overlapping independent authority root was refused: %v", err)
	}
}
