package admissionstore

import (
	"database/sql"
	"encoding/json"
	"errors"
	"path/filepath"
	"testing"
	"time"
)

func preJournalFixture(t *testing.T) (*Store, Record, *sql.DB) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "daemon.db")
	db, e := sql.Open("sqlite", path)
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { _ = db.Close() })
	if _, e = db.Exec(schema); e != nil {
		t.Fatal(e)
	}
	if _, e = db.Exec("INSERT INTO _dispatch_admission_meta VALUES('schema_version','2'),('authority_id','legacy-authority')"); e != nil {
		t.Fatal(e)
	}
	c := candidate()
	scope := scopedAuthority("legacy-authority", c.Scope, c.Kind)
	_, e = db.Exec("INSERT INTO dispatch_admissions(authority_scope,operation_key,operation_kind,input_digest,provider_admission_key,run_id,placement,frozen_request,session_ref) VALUES(?,?,?,?,?,'legacy-run','pool',?,?)", scope, c.Key, c.Kind, c.Digest, "legacy-provider", c.FrozenRequest, c.SessionRef)
	if e != nil {
		t.Fatal(e)
	}
	s := New(path)
	r, e := s.Lookup(t.Context(), c.Scope, c.Kind, c.Key, c.Digest)
	if e != nil {
		t.Fatal(e)
	}
	return s, r, db
}
func TestLegacyLookupThenRetirementInitializesAtomically(t *testing.T) {
	s, r, db := preJournalFixture(t)
	ok, e := s.DeleteIfRunMatches(t.Context(), r)
	if e != nil || !ok {
		t.Fatalf("legacy retirement failed: %v %v", ok, e)
	}
	var n int
	if e = db.QueryRow("SELECT count(*) FROM dispatch_admission_session_fences WHERE session_hash=?", sessionHash(r.SessionRef)).Scan(&n); e != nil || n != 1 {
		t.Fatal("retirement fence missing", n, e)
	}
	if _, e = s.Lookup(t.Context(), candidate().Scope, r.Kind, r.Key, r.Digest); !errors.Is(e, ErrNotFound) {
		t.Fatal(e)
	}
}
func TestPreJournalEntryPointsFailClosedWithoutMissingTables(t *testing.T) {
	for _, operation := range []string{"read", "begin", "finish", "seal", "grant", "ack", "inspect", "recover-begin", "recover-complete", "stamp"} {
		t.Run(operation, func(t *testing.T) {
			s, r, db := preJournalFixture(t)
			sel := RecoverySelector{Key: r.Key, RunID: r.Run.RunID}
			var e error
			switch operation {
			case "read":
				_, e = s.ReadSubmission(t.Context(), r)
			case "begin":
				_, e = s.BeginSubmission(t.Context(), r, DedupContract, "ledger", time.Now(), nil)
			case "finish":
				_, e = s.FinishSubmission(t.Context(), r, "token", "unknown")
			case "seal":
				_, e = s.SealUnused(t.Context(), r)
			case "grant":
				_, _, e = s.GrantEffect(t.Context(), r, 0, "reopen", json.RawMessage(`{}`))
			case "ack":
				e = s.AckEffect(t.Context(), r, 0, "reopen", "token")
			case "inspect":
				_, e = s.InspectRecovery(t.Context(), sel, "operator")
			case "recover-begin":
				_, e = s.BeginRecovery(t.Context(), sel, "operator", "plan")
			case "recover-complete":
				_, e = s.CompleteRecovery(t.Context(), sel, "operator", RecoveryEvidence{Version: 1})
			case "stamp":
				_, e = s.Stamp(t.Context(), r, time.Now())
			}
			if operation == "stamp" {
				if e != nil {
					t.Fatal(e)
				}
			} else if !errors.Is(e, ErrLegacy) {
				t.Fatalf("legacy refusal lost: %v", e)
			}
			var n int
			if e = db.QueryRow("SELECT count(*) FROM sqlite_master WHERE type='table' AND name='dispatch_enqueue_submissions'").Scan(&n); e != nil || n != 0 {
				t.Fatal("legacy evidence invented", n, e)
			}
		})
	}
}
