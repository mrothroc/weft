package adhoclease_test

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"wefthq.dev/weft/core/plugin/transport"
	"wefthq.dev/weft/core/timefmt"
	"wefthq.dev/weft/internal/daemon/adhoclease"
)

func TestAdhocReferenceLegacyUpgradeRequiresDrain(t *testing.T) {
	f := newUnopenedFixture(t)
	f.config.IssuerDirectory = filepath.Join(t.TempDir(), "issuer")
	if _, err := f.db.Exec(`INSERT INTO adhoc_run_epochs(run_id,attempt_counter,generation_counter) VALUES(?,1,1)`, f.request.Admission.RunID); err != nil {
		t.Fatal(err)
	}
	now := time.Unix(0, f.clock.Load()).UTC()
	var authority string
	if err := f.db.QueryRow(`SELECT value FROM _dispatch_admission_meta WHERE key='authority_id'`).Scan(&authority); err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.Exec(`INSERT INTO adhoc_grants(lease_token,authority_id,run_id,attempt,generation,owner_id,source_root,state,granted_at,expires_at,ttl_ns,cadence_ns) VALUES('legacy-token',?,?,1,1,'legacy-owner',?,'active',?,?,?,?)`, authority, f.request.Admission.RunID, f.request.SourceRoot, timefmt.Format(now), timefmt.Format(now.Add(time.Minute)), int64(time.Minute), int64(time.Second)); err != nil {
		t.Fatal(err)
	}
	s, err := adhoclease.Open(t.Context(), f.config)
	if s != nil {
		_ = s.Close()
	}
	var protocol *transport.ProtocolError
	if !errors.As(err, &protocol) || protocol.ErrorKind() != "adhoc_reference_legacy_recovery_required" {
		t.Fatalf("live v1 guard/grant was imported instead of refusing cutover: %v", err)
	}
	if _, err = os.Stat(f.config.IssuerDirectory); !os.IsNotExist(err) {
		t.Fatal("refused cutover exposed issuer state")
	}
	var marker string
	if err = f.db.QueryRow(`SELECT value FROM _dispatch_admission_meta WHERE key='schema_version'`).Scan(&marker); err != nil {
		t.Fatal(err)
	}
	if marker != "2" {
		t.Fatal("refused upgrade stranded old-host drain by advancing marker")
	}
}

func TestAdhocReferenceV1GrantWriteRefusedAfterCutover(t *testing.T) {
	f := newFixture(t)
	if _, err := f.db.Exec(`INSERT INTO adhoc_run_epochs(run_id,attempt_counter,generation_counter) VALUES(?,1,1)`, f.request.Admission.RunID); err != nil {
		t.Fatal(err)
	}
	now := time.Unix(0, f.clock.Load()).UTC()
	var authority string
	if err := f.db.QueryRow(`SELECT value FROM _dispatch_admission_meta WHERE key='authority_id'`).Scan(&authority); err != nil {
		t.Fatal(err)
	}
	_, err := f.db.Exec(`INSERT INTO adhoc_grants(lease_token,authority_id,run_id,attempt,generation,owner_id,source_root,state,granted_at,expires_at,ttl_ns,cadence_ns) VALUES('legacy-token',?,?,1,1,'legacy-owner',?,'active',?,?,?,?)`, authority, f.request.Admission.RunID, f.request.SourceRoot, timefmt.Format(now), timefmt.Format(now.Add(time.Minute)), int64(time.Minute), int64(time.Second))
	if err == nil {
		t.Fatal("already-open v1 authority allocated a grant after mandatory cutover")
	}
}

func TestAdhocReferenceWitnessOutsideRestorableRoots(t *testing.T) {
	for _, placement := range []string{"project", "runtime"} {
		t.Run(placement, func(t *testing.T) {
			f := newUnopenedFixture(t)
			parent := filepath.Dir(f.config.Path)
			if placement == "runtime" {
				parent = f.config.Layout.Root
			}
			f.config.IssuerDirectory = filepath.Join(parent, "issuer-witness")
			s, err := adhoclease.Open(t.Context(), f.config)
			if s != nil {
				if closeErr := s.Close(); closeErr != nil {
					t.Error(closeErr)
				}
			}
			if err == nil {
				t.Fatal("witness enrolled inside restorable project/runtime state")
			}
		})
	}
}
