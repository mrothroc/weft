//go:build unix

package cli

import (
	"context"
	"database/sql"
	"os"
	"testing"

	"wefthq.dev/weft/internal/daemon/adhoclease"
	"wefthq.dev/weft/internal/daemon/dispatch/admissionstore"
	"wefthq.dev/weft/internal/daemon/sqliteuri"
	"wefthq.dev/weft/internal/worker/runtimepath"
)

// TestAdhocGuardFDProbe is a re-exec helper for the private overlay's identity
// fd guard. Each mode has a distinct setup and asserted outcome in the parent:
//
//	live_other      raw descriptor held across O release -> panic state=live-other
//	concurrent      authority hook opens a raw descriptor during the authority
//	                open and holds it -> panic on the raw fd, not the authority fd
//	authority_open  authority store held open across O release -> no panic,
//	                guard trace state=live-authority and authority>=1
//	authority_closed authority store closed, then raw opened and held -> panic
//	                on the reused fd with state=live-other
//	closed_pending  raw reader closed while the authority store holds the inode
//	                lock -> no panic, guard trace state=closed-pending
func TestAdhocGuardFDProbe(t *testing.T) {
	mode := os.Getenv("GO_WEFT_GUARD_MODE")
	if mode == "" {
		return
	}
	path := os.Getenv("GO_WEFT_GUARD_DB")
	inputs := runtimepath.Capture()
	layout, err := inputs.Layout()
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := admissionstore.New(path).AdhocConfig(t.Context(), layout, inputs)
	if err != nil {
		t.Fatal(err)
	}
	openRaw := func() (*sql.DB, error) {
		raw, err := sql.Open("sqlite", sqliteuri.File(path, "mode=ro&_pragma=query_only(1)"))
		if err != nil {
			return nil, err
		}
		var n int
		if err = raw.QueryRow("SELECT count(*) FROM sqlite_master").Scan(&n); err != nil {
			_ = raw.Close()
			return nil, err
		}
		return raw, nil
	}
	openAuthority := func(scoped context.Context) (*adhoclease.Store, error) {
		return adhoclease.Open(scoped, cfg)
	}
	switch mode {
	case "live_other":
		held, err := openRaw()
		if err != nil {
			t.Fatal(err)
		}
		_ = adhoclease.WithEnrollmentOwnership(t.Context(), cfg, func(context.Context) error { return nil })
		_ = held.Close()
	case "authority_open":
		var store *adhoclease.Store
		_ = adhoclease.WithEnrollmentOwnership(t.Context(), cfg, func(scoped context.Context) error {
			var err error
			store, err = openAuthority(scoped)
			return err
		})
		if store != nil {
			_ = store.Close()
		}
	case "concurrent":
		var store *adhoclease.Store
		_ = adhoclease.WithEnrollmentOwnership(t.Context(), cfg, func(scoped context.Context) error {
			var err error
			store, err = openAuthority(scoped)
			return err
		})
		if store != nil {
			_ = store.Close()
		}
	case "authority_closed":
		var held *sql.DB
		err := adhoclease.WithEnrollmentOwnership(t.Context(), cfg, func(scoped context.Context) error {
			store, err := openAuthority(scoped)
			if err != nil {
				return err
			}
			if err := store.Close(); err != nil {
				return err
			}
			var openErr error
			held, openErr = openRaw()
			return openErr
		})
		_ = held.Close()
		if err == nil {
			t.Fatal("guard did not panic for authority_closed")
		}
	case "closed_pending":
		var store *adhoclease.Store
		if err := adhoclease.WithEnrollmentOwnership(t.Context(), cfg, func(scoped context.Context) error {
			var err error
			store, err = openAuthority(scoped)
			if err != nil {
				return err
			}
			raw, err := openRaw()
			if err != nil {
				return err
			}
			// Close the raw reader while the authority store holds the inode lock,
			// so SQLite parks its fd instead of closing it.
			return raw.Close()
		}); err != nil {
			t.Fatalf("closed-pending reader should not panic: %v", err)
		}
		if store != nil {
			_ = store.Close()
		}
	default:
		t.Fatalf("unknown guard probe mode %q", mode)
	}
}
