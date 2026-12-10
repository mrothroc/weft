//go:build unix

package cli

import (
	"database/sql"
	"errors"
	"fmt"
	"io"
	"os"
	"testing"
	"wefthq.dev/weft/internal/daemon/adhoclease"
	"wefthq.dev/weft/internal/daemon/dispatch/admissionstore"
	"wefthq.dev/weft/internal/daemon/sqliteuri"
	"wefthq.dev/weft/internal/worker/runtimepath"
)

// Re-exec helper: retain the native recovery locks only through the driver's
// pipe rendezvous. It never initializes or writes logical journal state.
func TestAdhocEnrollRecoveryReader(t *testing.T) {
	path := os.Getenv("GO_WEFT_RECOVERY_DB")
	if path == "" {
		return
	}
	if role := os.Getenv("GO_WEFT_BOOT_ROLE"); role == "direct-open" || role == "direct-effect" {
		cfg := adhoclease.Config{Path: os.Getenv("GO_WEFT_ACTUAL_PATH"), Layout: runtimepath.Layout{Root: os.Getenv("GO_WEFT_ACTUAL_RUNTIME")}, IssuerDirectory: os.Getenv("GO_WEFT_ACTUAL_ISSUER")}
		var opened interface{ Close() error }
		var err error
		if role == "direct-open" {
			opened, err = adhoclease.Open(t.Context(), cfg)
		} else {
			opened, err = adhoclease.OpenEffectAttachment(t.Context(), cfg.Path, cfg.Layout, cfg.IssuerDirectory)
		}
		if err != nil {
			var site interface{ EnrollmentSite() string }
			var code interface{ Code() int }
			leaf, sqliteCode := "unavailable", 0
			if errors.As(err, &site) {
				leaf = site.EnrollmentSite()
			}
			if errors.As(err, &code) {
				sqliteCode = code.Code()
			}
			t.Fatalf("actual-use %s failed: %v; sqlite: %d; leaf-site: %s", role, err, sqliteCode, leaf)
		}
		if err := opened.Close(); err != nil {
			t.Fatal(err)
		}
		return
	}
	if os.Getenv("GO_WEFT_BOOT_ROLE") == "wal-publisher" {
		db, err := sql.Open("sqlite", path)
		if err != nil {
			t.Fatal(err)
		}
		defer func() {
			if err := db.Close(); err != nil {
				t.Error(err)
			}
		}()
		if _, err := db.Exec("PRAGMA journal_mode=WAL; PRAGMA user_version=1; PRAGMA user_version=0"); err != nil {
			t.Fatal(err)
		}
		if _, err := os.Stdout.Write([]byte{'V'}); err != nil {
			t.Fatal(err)
		}
		var release [1]byte
		if _, err := io.ReadFull(os.Stdin, release[:]); err != nil {
			t.Fatal(err)
		}
		return
	}
	if os.Getenv("GO_WEFT_BOOT_ROLE") == "identity-reader" {
		_, err := admissionstore.New(path).ExistingAdhocConfig(t.Context(), runtimepath.Layout{}, runtimepath.Inputs{})
		if !errors.Is(err, admissionstore.ErrNotFound) {
			t.Fatalf("existing-only empty journal: %v", err)
		}
		trace := os.Getenv("GO_WEFT_ENROLL_CAUSE_TRACE")
		if err := os.WriteFile(trace, []byte(fmt.Sprintf("%T: %v\n", err, err)), 0600); err != nil { //nolint:gosec // Private cause-trace path supplied by the parent test fixture.
			t.Fatal(err)
		}
		t.Fatal(err)
	}
	db, e := sql.Open("sqlite", sqliteuri.File(path, "mode=ro&_pragma=query_only(1)&_pragma=busy_timeout(0)"))
	if e != nil {
		t.Fatal(e)
	}
	var count int
	if e = db.QueryRow("SELECT count(*) FROM sqlite_master").Scan(&count); e != nil {
		t.Fatal(e)
	}
	if e = db.Close(); e != nil {
		t.Fatal(e)
	}
	os.Exit(0)
}
