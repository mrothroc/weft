package admissionstore

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"
)

func TestProviderMigrationPreservesHistoricalUncertainJournal(t *testing.T) {
	path := filepath.Join(t.TempDir(), "daemon.db")
	ddl, err := os.ReadFile("testdata/before_provider_receipts.sql")
	if err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec(string(ddl)); err != nil {
		t.Fatal(err)
	}
	scope := scopedAuthority("historical-authority", "owner/queue", "enqueue")
	frozen := []byte("{ \"history\": true }")
	state := []byte(`{"Outcome":"unknown","Effects":{"abandon":{"ID":"old-effect","Digest":"old-digest","State":"intent","Origin":"old-origin","Command":{"opaque":"command"}}}}`)
	if _, err = db.Exec(`INSERT INTO dispatch_admissions(authority_scope,operation_key,operation_kind,input_digest,provider_admission_key,run_id,placement,frozen_request,session_ref) VALUES(?,'old-key','enqueue','old-input','old-provider','old-run','pool',?,'old-session')`, scope, frozen); err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec(`INSERT INTO dispatch_enqueue_submissions(run_id,authority_scope,operation_key,operation_kind,input_digest,session_ref,provider_admission_key,contract,namespace,namespace_mode,request,state) VALUES('old-run',?,'old-key','enqueue','old-input','old-session','old-provider',?,'old-ns','attested',?,?)`, scope, DedupContract, frozen, state); err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec(`INSERT INTO dispatch_enqueue_attempts VALUES('old-invocation','old-run','old-request-digest','unknown')`); err != nil {
		t.Fatal(err)
	}
	if err = db.Close(); err != nil {
		t.Fatal(err)
	}
	s := New(path)
	before, err := s.Lookup(t.Context(), "owner/queue", "enqueue", "old-key", "old-input")
	if err != nil {
		t.Fatal(err)
	}
	beforeState, err := s.ReadSubmission(t.Context(), before)
	if err != nil {
		t.Fatal(err)
	}
	if err := preparationPort(t, s).PrepareSession(t.Context(), "scope", "enqueue", "new-key", digest([]byte("input")), prepRequest(t, "migration-prep"), time.Now()); err != nil {
		t.Fatal(err)
	}
	after, err := s.Lookup(t.Context(), "owner/queue", "enqueue", "old-key", "old-input")
	if err != nil {
		t.Fatal(err)
	}
	afterState, err := s.ReadSubmission(t.Context(), after)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(before, after) || !reflect.DeepEqual(beforeState, afterState) {
		t.Fatal("migration rewrote historical identity or uncertain evidence")
	}
	if _, err = epochPort(t, s).BeginProviderEpoch(t.Context(), after); !errors.Is(err, ErrLegacy) {
		t.Fatal("migration invented provider authority", err)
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
	var keptState, keptRequest []byte
	var authority, marker, attempt string
	if err = db.QueryRow("SELECT state,request FROM dispatch_enqueue_submissions WHERE run_id='old-run'").Scan(&keptState, &keptRequest); err != nil {
		t.Fatal(err)
	}
	if err = db.QueryRow("SELECT value FROM _dispatch_admission_meta WHERE key='authority_id'").Scan(&authority); err != nil {
		t.Fatal(err)
	}
	if err = db.QueryRow("SELECT value FROM _dispatch_admission_meta WHERE key='provider_schema_version'").Scan(&marker); err != nil {
		t.Fatal(err)
	}
	if err = db.QueryRow("SELECT outcome FROM dispatch_enqueue_attempts WHERE token='old-invocation'").Scan(&attempt); err != nil {
		t.Fatal(err)
	}
	if string(keptState) != string(state) || string(keptRequest) != string(frozen) || authority != "historical-authority" || marker != providerSchemaVersion || attempt != "unknown" {
		t.Fatal("historical bytes, authority, marker or invocation changed")
	}
}

func TestProviderPreparationCountsIntentsWithoutAnyGrant(t *testing.T) {
	started := time.Now()
	s := New(filepath.Join(t.TempDir(), "daemon.db"))
	p := preparationPort(t, s)
	base := prepRequest(t, "base")
	var requests []json.RawMessage
	for i := 0; i < 12; i++ {
		var r map[string]json.RawMessage
		if err := json.Unmarshal(base, &r); err != nil {
			t.Fatal(err)
		}
		id, err := json.Marshal(fmt.Sprintf("unsent-%d", i))
		if err != nil {
			t.Fatal(err)
		}
		r["preparation_id"] = id
		raw, err := json.Marshal(r)
		if err != nil {
			t.Fatal(err)
		}
		requests = append(requests, raw)
	}
	for range 2 {
		for i, raw := range requests {
			if err := p.PrepareSession(t.Context(), "scope", "enqueue", fmt.Sprintf("key-%d", i), digest([]byte("input")), raw, time.Now()); err != nil {
				t.Fatal(err)
			}
		}
	}
	db, err := sql.Open("sqlite", s.path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := db.Close(); err != nil {
			t.Error(err)
		}
	}()
	var count, granted, handles, pageCount, pageSize, free int
	if err = db.QueryRow("SELECT count(*),sum(CASE WHEN ownership_token<>'' THEN 1 ELSE 0 END) FROM dispatch_preparations").Scan(&count, &granted); err != nil {
		t.Fatal(err)
	}
	if err = db.QueryRow("SELECT count(*) FROM dispatch_provider_handles").Scan(&handles); err != nil {
		t.Fatal(err)
	}
	if count != 12 || granted != 0 || handles != 0 {
		t.Fatalf("host intent cardinality incorrect H=%d grants=%d handles=%d", count, granted, handles)
	}
	for pragma, dst := range map[string]*int{"page_count": &pageCount, "page_size": &pageSize, "freelist_count": &free} {
		if err = db.QueryRow("PRAGMA " + pragma).Scan(dst); err != nil {
			t.Fatal(err)
		}
	}
	var walBytes int64
	if info, err := os.Stat(s.path + "-wal"); err == nil {
		walBytes = info.Size()
	} else if !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	t.Logf("host H=%d P=0 C=0 O=%d handles=%d I=0 bytes=%d freelist_bytes=%d wal_bytes=%d elapsed=%s; exact replay retained H", count, count, handles, pageCount*pageSize, free*pageSize, walBytes, time.Since(started))
}
