package adhoclease_test

import (
	"database/sql"
	"errors"
	"os"
	"strings"
	"testing"

	"wefthq.dev/weft/internal/daemon/adhoclease"
)

func issuerJournalMode(t *testing.T, db *sql.DB, statement, want string) {
	t.Helper()
	var mode string
	if err := db.QueryRowContext(t.Context(), statement).Scan(&mode); err != nil || mode != want {
		t.Fatalf("%s = %q, %v, want %q", statement, mode, err, want)
	}
}

func TestIssuerStoreRequiresWAL(t *testing.T) {
	for _, entry := range []string{"wal", "preparation", "main", "attachment"} {
		t.Run(entry, func(t *testing.T) {
			var f *fixture
			if entry == "preparation" {
				f = newUnopenedFixture(t)
			} else {
				f = newFixture(t)
				if err := f.store.Close(); err != nil {
					t.Fatal(err)
				}
				f.store = nil
			}
			if entry == "wal" {
				issuerJournalMode(t, f.db, "PRAGMA main.journal_mode", "wal")
				s, err := adhoclease.Open(t.Context(), f.config)
				if err != nil {
					t.Fatal(err)
				}
				f.store = s
				return
			}
			issuerJournalMode(t, f.db, "PRAGMA main.journal_mode=DELETE", "delete")
			var err error
			if entry == "attachment" {
				a, openErr := adhoclease.OpenEffectAttachment(t.Context(), f.config.Path, f.config.Layout, f.config.IssuerDirectory)
				if a != nil {
					_ = a.Close()
					t.Fatal("non-WAL effect attachment was published")
				}
				err = openErr
			} else {
				s, openErr := adhoclease.Open(t.Context(), f.config)
				if s != nil {
					_ = s.Close()
					t.Fatal("non-WAL writable issuer was published")
				}
				err = openErr
			}
			var typed interface{ ErrorKind() string }
			if !errors.As(err, &typed) || typed.ErrorKind() != "adhoc_issuer_journal_mode" ||
				!strings.Contains(err.Error(), "delete") || !strings.Contains(err.Error(), "weft adhoc enable-wal") {
				t.Fatalf("issuer refusal = %v, want typed refusal naming delete and enable-wal", err)
			}
			issuerJournalMode(t, f.db, "PRAGMA main.journal_mode", "delete")
			if entry == "preparation" {
				var pending int
				err := f.db.QueryRowContext(t.Context(), "SELECT count(*) FROM _dispatch_admission_meta WHERE key='adhoc_enrollment'").Scan(&pending)
				if err != nil || pending != 0 {
					t.Fatalf("non-WAL preparation wrote a pending receipt: count=%d err=%v", pending, err)
				}
				if _, err := os.Stat(f.config.IssuerDirectory); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("non-WAL preparation touched issuer directory: %v", err)
				}
			}
		})
	}
}
