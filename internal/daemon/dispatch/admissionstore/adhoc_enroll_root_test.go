package admissionstore

import (
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"wefthq.dev/weft/internal/daemon/adhoclease"
)

func requireEnrollmentRootConflict(t *testing.T, err error) {
	t.Helper()
	var kind interface{ ErrorKind() string }
	if !errors.As(err, &kind) || kind.ErrorKind() != adhoclease.EnrollmentAuthorityRootMismatchKind {
		t.Fatalf("expected authority root conflict, got %v", err)
	}
}

func TestEnrollmentRejectsUnusableRecordedRoot(t *testing.T) {
	ctx := t.Context()
	s, layout, inputs := bootstrapOwnerFixture(t)
	if err := s.Initialize(ctx); err != nil {
		t.Fatal(err)
	}
	for _, value := range []string{"", "relative"} {
		if err := s.immediate(ctx, func(conn *sql.Conn) error {
			_, e := conn.ExecContext(ctx, "INSERT OR REPLACE INTO _dispatch_admission_meta(key,value) VALUES(?,?)", adhoclease.AuthorityRootKey, value)
			return e
		}); err != nil {
			t.Fatal(err)
		}
		if s.RecordedAuthorityRootAdvice(ctx, inputs.AuthorityDir) != "" {
			t.Fatal("unsafe locator was offered as advice")
		}
		_, err := s.EnrollAdhocAuthority(ctx, layout, inputs, false)
		requireEnrollmentRootConflict(t, err)
		if _, err := os.Lstat(inputs.AuthorityDir); !os.IsNotExist(err) {
			t.Fatalf("invalid record allowed authority creation: %v", err)
		}
	}
}

// Simulate a competing first record after the read-only classification.
// Rotation reaches the administrative writer without needing any new keys
// or directories before the transaction.
func TestEnrollmentVerifiesInsertedAuthorityRoot(t *testing.T) {
	ctx := t.Context()
	s, layout, inputs := bootstrapOwnerFixture(t)
	first, err := s.EnrollAdhocAuthority(ctx, layout, inputs, false)
	if err != nil {
		t.Fatal(err)
	}
	err = s.immediate(ctx, func(conn *sql.Conn) error {
		if _, e := conn.ExecContext(ctx, "DELETE FROM _dispatch_admission_meta WHERE key=?", adhoclease.AuthorityRootKey); e != nil {
			return e
		}
		_, e := conn.ExecContext(ctx, `CREATE TRIGGER conflicting_root AFTER INSERT ON _dispatch_admission_meta
			WHEN NEW.key='adhoc_authority_root' BEGIN
				UPDATE _dispatch_admission_meta SET value='/other' WHERE key=NEW.key;
			END`)
		return e
	})
	if err != nil {
		t.Fatal(err)
	}
	replay, err := s.EnrollAdhocAuthority(ctx, layout, inputs, false)
	if err != nil || replay != first {
		t.Fatalf("legacy replay: %+v %v", replay, err)
	}
	if _, ok, err := s.RecordedAuthorityRoot(ctx); err != nil || ok {
		t.Fatalf("legacy replay backfilled locator: %v", err)
	}
	_, err = s.EnrollAdhocAuthority(ctx, layout, inputs, true)
	requireEnrollmentRootConflict(t, err)
	if _, ok, err := s.RecordedAuthorityRoot(ctx); err != nil || ok {
		t.Fatalf("locator write escaped rollback: %v", err)
	}
	replay, err = s.EnrollAdhocAuthority(ctx, layout, inputs, false)
	if err != nil || replay != first {
		t.Fatalf("failed rotation changed issuer: %+v %v", replay, err)
	}
	if err = s.immediate(ctx, func(conn *sql.Conn) error {
		var draining bool
		if e := conn.QueryRowContext(ctx, "SELECT draining FROM adhoc_issuer_epochs WHERE current=1").Scan(&draining); e != nil {
			return e
		}
		if draining {
			return errors.New("refused rotation requested drain")
		}
		_, e := conn.ExecContext(ctx, "DROP TRIGGER conflicting_root")
		return e
	}); err != nil {
		t.Fatal(err)
	}
	rotated, err := s.EnrollAdhocAuthority(ctx, layout, inputs, true)
	if err != nil || rotated.IssuerEpoch == first.IssuerEpoch {
		t.Fatalf("rotation: %+v %v", rotated, err)
	}
	if root, ok, err := s.RecordedAuthorityRoot(ctx); err != nil || !ok || root != inputs.AuthorityDir {
		t.Fatalf("rotation failed to record authority root: %v", err)
	}
}

func TestEnrollmentRechecksAuthorityRootAfterProbe(t *testing.T) {
	ctx := t.Context()
	s, layout, inputs := bootstrapOwnerFixture(t)
	if err := s.Initialize(ctx); err != nil {
		t.Fatal(err)
	}
	// The outer eligibility read observed no locator. Introduce one immediately
	// before the held bootstrap reads the journal, while the source is eligible.
	recorded := filepath.Join(inputs.Home, "original")
	s.beforeEnrollmentProbe = func() {
		if err := s.immediate(ctx, func(conn *sql.Conn) error {
			_, e := conn.ExecContext(ctx, "INSERT INTO _dispatch_admission_meta(key,value) VALUES(?,?)", adhoclease.AuthorityRootKey, recorded)
			return e
		}); err != nil {
			t.Fatal(err)
		}
	}
	_, err := s.EnrollAdhocAuthority(ctx, layout, inputs, false)
	requireEnrollmentRootConflict(t, err)
	for _, path := range []string{inputs.AuthorityDir, recorded} {
		if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("mismatch touched %s: %v", path, err)
		}
	}
	s.beforeEnrollmentProbe = nil
	inputs.AuthorityDir = recorded
	if _, err := s.EnrollAdhocAuthority(ctx, layout, inputs, false); err != nil {
		t.Fatalf("matching root after refusal: %v", err)
	}
	alias := filepath.Join(inputs.Home, "alias")
	if err := os.Symlink(recorded, alias); err != nil {
		t.Fatal(err)
	}
	inputs.AuthorityDir = alias
	if _, err := s.EnrollAdhocAuthority(ctx, layout, inputs, false); err != nil {
		t.Fatalf("alias of recorded root: %v", err)
	}
}
