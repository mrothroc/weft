package adhoclease_test

import (
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"wefthq.dev/weft/internal/daemon/adhoclease"
)

func TestAdhocReferenceDrainedLegacyOriginEnrollmentProductionOpener(t *testing.T) {
	f := newUnopenedFixture(t, true)
	var original string
	if err := f.db.QueryRow(`SELECT value FROM _dispatch_admission_meta WHERE key='authority_id'`).Scan(&original); err != nil {
		t.Fatal(err)
	}

	const archivalQuery = `SELECT json_array(
 (SELECT CAST(receipt AS TEXT) FROM adhoc_operations WHERE operation_id='archival-progress'),
 (SELECT phase FROM adhoc_task_bindings WHERE binding_id='archival-binding'),
 (SELECT state FROM adhoc_grants WHERE lease_token='archival-token'),
 (SELECT drain_receipt FROM adhoc_execution_drains WHERE execution_id='archival-execution'),
 (SELECT run_id FROM dispatch_admissions WHERE operation_key='archival-operation'))`
	var history string
	if err := f.db.QueryRow(archivalQuery).Scan(&history); err != nil {
		t.Fatal(err)
	}
	store, err := adhoclease.Open(t.Context(), f.config)
	if err != nil {
		t.Fatal(err)
	}
	f.store = store

	var preserved string
	if err := f.db.QueryRow(archivalQuery).Scan(&preserved); err != nil || history != preserved {
		t.Fatalf("legacy origin changed historical evidence: %s != %s: %v", history, preserved, err)
	}
	var audit string
	if err := f.db.QueryRow(`SELECT value FROM _dispatch_admission_meta WHERE key='legacy_origin_enrollment'`).Scan(&audit); err != nil {
		t.Fatal("drained legacy origin was not audited:", err)
	}
	var record map[string]any
	if err := json.Unmarshal([]byte(audit), &record); err != nil {
		t.Fatal(err)
	}
	if record["issuer_id"] != original || len(audit) > 2048 {
		t.Fatalf("origin changed or audit unbounded: %s", audit)
	}
	grant := f.grant(t)
	if err := store.Fence(t.Context(), grant); err != nil {
		t.Fatal("post-upgrade ad hoc grant could not fence:", err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	store, err = adhoclease.Open(t.Context(), f.config)
	if err != nil {
		t.Fatal(err)
	}
	f.store = store
	var again string
	if err := f.db.QueryRow(`SELECT value FROM _dispatch_admission_meta WHERE key='legacy_origin_enrollment'`).Scan(&again); err != nil || again != audit {
		t.Fatalf("origin reenrolled: %q %v", again, err)
	}
}

func TestAdhocReferenceLegacyOriginEnrollmentRefusesLiveState(t *testing.T) {
	cases := map[string]string{
		"acquiring":       `UPDATE adhoc_grants SET state='acquiring'`,
		"active":          `UPDATE adhoc_grants SET state='active'`,
		"settling":        `UPDATE adhoc_grants SET state='settling'`,
		"revoking":        `UPDATE adhoc_grants SET state='revoking'`,
		"binding":         `UPDATE adhoc_task_bindings SET phase='held'`,
		"pending":         `UPDATE adhoc_operations SET state='pending'`,
		"uncertain":       `UPDATE adhoc_operations SET state='uncertain'`,
		"launch":          `UPDATE adhoc_execution_drains SET phase='launch_pending'`,
		"running":         `UPDATE adhoc_execution_drains SET phase='running'`,
		"draining":        `UPDATE adhoc_execution_drains SET phase='draining'`,
		"unknown":         `UPDATE adhoc_execution_drains SET phase='unknown'`,
		"malformed-proof": `UPDATE adhoc_execution_drains SET drain_receipt='{}'`,
	}
	for name, mutation := range cases {
		t.Run(name, func(t *testing.T) {
			f := newUnopenedFixture(t, true)
			if _, err := f.db.Exec(mutation); err != nil {
				t.Fatal(err)
			}
			store, err := adhoclease.Open(t.Context(), f.config)
			if store != nil {
				if e := store.Close(); e != nil {
					t.Error(e)
				}
			}
			if err == nil || !strings.Contains(err.Error(), "drain with the previous host") {
				t.Fatalf("live legacy state admitted: %v", err)
			}
			var version string
			if err := f.db.QueryRow(`SELECT value FROM _dispatch_admission_meta WHERE key='schema_version'`).Scan(&version); err != nil || version != "2" {
				t.Fatalf("failed cutover changed legacy marker: %s %v", version, err)
			}
			if _, err := os.Stat(f.config.IssuerDirectory); !os.IsNotExist(err) {
				t.Fatalf("live legacy state allocated authority: %v", err)
			}
		})
	}
}

func TestAdhocReferenceLegacyOriginBoundary(t *testing.T) {
	f := newUnopenedFixture(t, true)
	copied := filepath.Join(t.TempDir(), "daemon.db")
	if _, err := f.db.Exec(`VACUUM INTO ?`, copied); err != nil {
		t.Fatal(err)
	}
	// VACUUM INTO produces a rollback-journal image. Exercise origin rules
	// on a valid writable issuer journal independently of the mode refusal.
	db, err := sql.Open("sqlite", copied)
	if err != nil {
		t.Fatal(err)
	}
	var mode string
	err = db.QueryRowContext(t.Context(), "PRAGMA journal_mode=WAL").Scan(&mode)
	if err = errors.Join(err, db.Close()); err != nil || mode != "wal" {
		t.Fatalf("copied journal mode = %q, %v", mode, err)
	}
	cfg := f.config
	cfg.Path = copied
	b, err := adhoclease.Open(t.Context(), cfg)
	if err != nil {
		t.Fatal("eligible legacy first origin could not enroll:", err)
	}
	if err = b.Close(); err != nil {
		t.Fatal(err)
	}
	a, err := adhoclease.Open(t.Context(), f.config)
	if a != nil {
		if err := a.Close(); err != nil {
			t.Error(err)
		}
	}
	if err == nil {
		t.Fatal("second legacy origin reset retained witness")
	}
	// The original pre-cutover copy is a restore of the enrolled identity too:
	// it cannot mint a replacement origin capability over the retained witness.
	if _, err = f.db.Exec(`DELETE FROM _dispatch_admission_meta WHERE key='adhoc_enrollment'`); err != nil {
		t.Fatal(err)
	}
	a, err = adhoclease.Open(t.Context(), f.config)
	if a != nil {
		if err := a.Close(); err != nil {
			t.Error(err)
		}
	}
	if err == nil {
		t.Fatal("pre-cutover snapshot reset enrolled witness")
	}
}

func TestAdhocReferenceEmptyLegacyOriginEnrollment(t *testing.T) {
	f := newUnopenedFixture(t, true)
	if _, err := f.db.Exec(`DELETE FROM adhoc_operations WHERE lease_token='archival-token'; DELETE FROM adhoc_execution_drains WHERE lease_token='archival-token'; DELETE FROM adhoc_task_bindings WHERE lease_token='archival-token'; DELETE FROM adhoc_grants WHERE lease_token='archival-token'; DELETE FROM adhoc_run_epochs WHERE run_id='archival-run'; DELETE FROM dispatch_admissions WHERE run_id='archival-run';`); err != nil {
		t.Fatal(err)
	}
	var err error
	f.store, err = adhoclease.Open(t.Context(), f.config)
	if err != nil {
		t.Fatal(err)
	}
	if err = f.store.Fence(t.Context(), f.grant(t)); err != nil {
		t.Fatal(err)
	}
}
