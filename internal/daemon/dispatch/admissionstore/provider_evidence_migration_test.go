package admissionstore

import (
	"database/sql"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestProviderReceiptEvidenceUpgradePreservesAuthorityAndHighWater(t *testing.T) {
	path := filepath.Join(t.TempDir(), "daemon.db")
	old, err := os.ReadFile("testdata/before_provider_receipts.sql")
	if err != nil {
		t.Fatal(err)
	}
	provider, err := os.ReadFile("testdata/provider_receipts_v1.sql")
	if err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec(string(old) + string(provider)); err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec(`INSERT INTO dispatch_provider_handles VALUES('old-scope','old-key',7,'old-claim','old-run','private-old-handle','old-ns','old-binding')`); err != nil {
		t.Fatal(err)
	}
	if err = db.Close(); err != nil {
		t.Fatal(err)
	}
	s := New(path)
	if err = s.PrepareSession(t.Context(), "scope", "enqueue", "key", digest([]byte("input")), prepRequest(t, "new-prep"), time.Now()); err != nil {
		t.Fatal(err)
	}
	db, err = sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := db.Close(); err != nil {
			t.Error(err)
		}
	}()
	var authority, version, token, claim string
	var generation, evidence int
	if err = db.QueryRow("SELECT value FROM _dispatch_admission_meta WHERE key='authority_id'").Scan(&authority); err != nil {
		t.Fatal(err)
	}
	if err = db.QueryRow("SELECT value FROM _dispatch_admission_meta WHERE key='provider_schema_version'").Scan(&version); err != nil {
		t.Fatal(err)
	}
	if err = db.QueryRow("SELECT generation,claim_id,token FROM dispatch_provider_handles WHERE authority_scope='old-scope'").Scan(&generation, &claim, &token); err != nil {
		t.Fatal(err)
	}
	if err = db.QueryRow("SELECT count(*) FROM dispatch_provider_evidence").Scan(&evidence); err != nil {
		t.Fatal(err)
	}
	if authority != "historical-authority" || version != providerSchemaVersion || generation != 7 || claim != "old-claim" || token != "private-old-handle" || evidence != 0 {
		t.Fatal("evidence migration changed retained authority or fabricated receipts")
	}
}
