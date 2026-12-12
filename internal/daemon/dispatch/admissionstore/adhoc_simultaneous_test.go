//go:build unix

package admissionstore

import (
	"database/sql"
	"errors"
	"os"
	"testing"

	"wefthq.dev/weft/internal/daemon/adhoclease"
	"wefthq.dev/weft/internal/sqliteguard"
)

func TestAdhocEnrollSimultaneousWitnessConverges(t *testing.T) {
	creator, layout, inputs := bootstrapOwnerFixture(t)
	if err := os.Mkdir(inputs.AuthorityDir, 0700); err != nil {
		t.Fatal(err)
	}

	// Nest the observer inside the creator's last close. At this point
	// genesis is committed and the creator still owns source exclusion.
	var second adhoclease.IssuerEnrollment
	var observerErr error
	attempted := false
	creator.beforeEnrollmentClose = func(attached *sql.DB) {
		reader := New(creator.path)
		reader.beforeEnrollmentProbe = func() {
			// SQLite tries an EXCLUSIVE database lock on last WAL close.
			// Make that same attempt on the creator's connection and hold
			// any successful lock across the observer's zero-wait probe.
			attempted = true
			_, err := attached.ExecContext(t.Context(), "PRAGMA busy_timeout=0; PRAGMA locking_mode=EXCLUSIVE; BEGIN EXCLUSIVE")
			if err != nil && !sqliteguard.IsContention(err) {
				t.Fatal(err)
			}
			t.Logf("creator exclusive lock attempt: %v", err)
		}
		second, observerErr = reader.EnrollAdhocAuthority(t.Context(), layout, inputs, false)
	}
	first, err := creator.EnrollAdhocAuthority(t.Context(), layout, inputs, false)
	if err != nil || first.IssuerID == "" || first.IssuerEpoch == "" {
		t.Fatalf("creator: %+v, %v", first, err)
	}
	if !attempted {
		t.Fatal("missed completed enrollment handoff")
	}
	if observerErr != nil {
		var state interface{ EnrollmentState() string }
		if errors.As(observerErr, &state) {
			t.Fatalf("second enrollment: %s: %v", state.EnrollmentState(), observerErr)
		}
		t.Fatal(observerErr)
	}
	if second != first {
		t.Fatalf("issuer changed: first=%+v second=%+v", first, second)
	}
}
