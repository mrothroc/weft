//go:build unix

package cli

import (
	"database/sql"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"wefthq.dev/weft/internal/daemon/adhoclease"
)

func TestAdhocEnrollErrorKinds(t *testing.T) {
	f := newEnrollmentFixture(t)
	out, diag, e := f.invoke(t, "--rotate")
	enrollmentKind(t, out, diag, e, "adhoc_enrollment_missing")
	if _, e = os.Stat(filepath.Join(f.root, ".weft")); !os.IsNotExist(e) {
		t.Fatal("missing rotation created journal")
	}
	t.Run("maintenance-runtime", testAdhocEnrollMaintenanceRuntimeFailure)
}

func TestAdhocEnrollRotateLiveGrant(t *testing.T) {
	base := captureFixtureInputs()
	t.Parallel()
	fixture := newIssuerProcessFixture(t, "normal", true, base)
	f := explicitEnrollmentFixture{root: fixture.root, inputs: fixture.inputs}
	first := f.enroll(t)
	before := enrollmentFiles(t, fixture.cfg.IssuerDirectory)
	out, diag, e := f.invoke(t, "--rotate")
	enrollmentKind(t, out, diag, e, "adhoc_reference_recovery_required")
	if first != f.enroll(t) {
		t.Fatal("busy rotation retired the current epoch")
	}
	db, e := sql.Open("sqlite", "file:"+fixture.cfg.Path+"?mode=ro&_pragma=query_only(1)")
	if e != nil {
		t.Fatal(e)
	}
	var drain int
	e = db.QueryRow(`SELECT draining FROM adhoc_issuer_epochs WHERE current=1`).Scan(&drain)
	ce := db.Close()
	if e != nil || ce != nil || drain != 1 {
		t.Fatalf("busy rotation did not durably retain drain: %d %v %v", drain, e, ce)
	}
	after := enrollmentFiles(t, fixture.cfg.IssuerDirectory)
	var keysBefore, keysAfter int
	for p := range before {
		if strings.HasSuffix(p, ".key") {
			keysBefore++
		}
	}
	for p := range after {
		if strings.HasSuffix(p, ".key") {
			keysAfter++
		}
	}
	if keysBefore != keysAfter {
		t.Fatal("busy rotation generated a successor key")
	}
	s, e := adhoclease.Open(t.Context(), fixture.cfg)
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() {
		if err := s.Close(); err != nil {
			t.Error(err)
		}
	})
	if e = s.RotateReferenceIssuer(t.Context()); e == nil {
		t.Fatal("live grant became retireable after reopen")
	}
}
