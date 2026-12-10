package adhoclease_test

import (
	"context"
	"errors"
	"os"
	"testing"

	"wefthq.dev/weft/internal/daemon/adhoclease"
	"wefthq.dev/weft/internal/sqliteguard"
)

func TestM0PreEnrollmentBeforeFilesystemEffect(t *testing.T) {
	for _, entry := range []string{"enroll", "open"} {
		t.Run(entry, func(t *testing.T) {
			f := newUnopenedFixture(t, true)
			delegatedMaintenanceFence(t, f.config.Path)
			var err error
			if entry == "enroll" {
				_, err = adhoclease.EnrollIssuer(t.Context(), f.config, false)
			} else {
				s, e := adhoclease.Open(t.Context(), f.config)
				err = e
				if s != nil {
					_ = s.Close()
				}
			}
			var refusal *sqliteguard.MaintenanceError
			if !errors.As(err, &refusal) || refusal.SessionID != "delegate-session" {
				t.Fatalf("wrong maintenance refusal: %v", err)
			}
			if _, err = os.Lstat(f.config.IssuerDirectory); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("fenced source created authority directory: %v", err)
			}
		})
	}
}
func TestM0EnrollmentPendingCrashBlocksBegin(t *testing.T) {
	f := newUnopenedFixture(t, true)
	crashed := errors.New("stop after original pending receipt")
	err := adhoclease.WithEnrollmentPreparation(t.Context(), f.config, nil, func(context.Context) error { return crashed })
	if !errors.Is(err, crashed) {
		t.Fatal(err)
	}
	if _, err = os.Lstat(f.config.IssuerDirectory); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("preparation created authority before the caller", err)
	}
	var pending int
	if err = f.db.QueryRow(`SELECT count(*) FROM _dispatch_admission_meta WHERE key='adhoc_enrollment'`).Scan(&pending); err != nil || pending != 1 {
		t.Fatal("original pending receipt missing", pending, err)
	}
	called := false
	err = adhoclease.WithMaintenanceQuiescence(t.Context(), f.config, func(adhoclease.MaintenanceQuiescence) error { called = true; return nil })
	if err == nil || called {
		t.Fatal("incomplete enrollment certified clear", err)
	}
}
