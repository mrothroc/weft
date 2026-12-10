package admissionstore

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"fmt"
	"path/filepath"
	"testing"
	"time"
)

func safetyStore(t *testing.T) (*Store, Record, *sql.DB) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "daemon.db")
	s := New(path)
	r, _, e := s.Resolve(t.Context(), candidate(), func() string { return "stored-run" })
	if e != nil {
		t.Fatal(e)
	}
	db, e := sql.Open("sqlite", path)
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Error(err)
		}
	})
	return s, r, db
}
func retiredTestKey(id string) string {
	return fmt.Sprintf("retired_session:v1:%x", sha256.Sum256([]byte(id)))
}

type conditionalDeleter interface {
	DeleteIfRunMatches(context.Context, Record) (bool, error)
}

func deleteSafety(t *testing.T, s *Store, r Record) (bool, error) {
	t.Helper()
	d, ok := any(s).(conditionalDeleter)
	if !ok {
		t.Fatal("conditional deletion missing")
	}
	return d.DeleteIfRunMatches(t.Context(), r)
}
func TestDeleteIfRunMatchesRejectsOnlyWrongRun(t *testing.T) {
	s, r, db := safetyStore(t)
	probe := r
	probe.Run.RunID = "wrong-run"
	matched, e := deleteSafety(t, s, probe)
	if e != nil || matched {
		t.Fatalf("wrong-run delete matched=%v err=%v", matched, e)
	}
	var count int
	if e := db.QueryRow("SELECT count(*) FROM dispatch_admissions WHERE run_id=?", r.Run.RunID).Scan(&count); e != nil || count != 1 {
		t.Fatalf("row=%d err=%v", count, e)
	}
	if e := db.QueryRow("SELECT count(*) FROM _dispatch_admission_meta WHERE key=?", retiredTestKey(r.SessionRef)).Scan(&count); e != nil || count != 0 {
		t.Fatalf("unexpected retirement=%d err=%v", count, e)
	}
}
func TestDeleteRetiresSessionAtomically(t *testing.T) {
	s, r, db := safetyStore(t)
	// Refuse the marker write to prove the deletion rolls back with it.
	if _, e := db.Exec("CREATE TRIGGER fail_retirement BEFORE INSERT ON dispatch_admission_session_fences BEGIN SELECT RAISE(ABORT,'injected marker failure'); END"); e != nil {
		t.Fatal(e)
	}
	if _, e := deleteSafety(t, s, r); e == nil {
		t.Fatal("marker failure ignored")
	}
	var count int
	if e := db.QueryRow("SELECT count(*) FROM dispatch_admissions").Scan(&count); e != nil || count != 1 {
		t.Fatalf("non-atomic delete: %d %v", count, e)
	}
	if _, e := db.Exec("DROP TRIGGER fail_retirement"); e != nil {
		t.Fatal(e)
	}
	if ok, e := deleteSafety(t, s, r); e != nil || !ok {
		t.Fatalf("delete=%v %v", ok, e)
	}
	c := candidate()
	if _, _, e := s.Resolve(t.Context(), c, func() string { t.Fatal("minted retired session"); return "" }); e == nil {
		t.Fatal("retired session admitted")
	}
	c.SessionRef = "fresh"
	fresh, _, e := s.Resolve(t.Context(), c, func() string { return "fresh-run" })
	if e != nil {
		t.Fatal(e)
	}
	if ok, e := deleteSafety(t, s, r); e != nil || ok {
		t.Fatalf("old delete touched replacement: %v %v", ok, e)
	}
	if _, e := s.Stamp(t.Context(), fresh, time.Now()); e != nil {
		t.Fatal(e)
	}
}
func TestResolveExclusiveSessionAcrossScopesAndKinds(t *testing.T) {
	s, _, _ := safetyStore(t)
	for _, kind := range []string{"enqueue", "redispatch"} {
		c := candidate()
		c.Scope = "different-scope"
		c.Kind = kind
		c.Key = "other-key"
		if _, _, e := s.Resolve(t.Context(), c, func() string { t.Fatal("minted shared session"); return "" }); e == nil {
			t.Fatal("shared session admitted")
		}
	}
}
func TestStampRejectsRetiredSessionAndSharedBindings(t *testing.T) {
	for _, mode := range []string{"retired", "shared"} {
		t.Run(mode, func(t *testing.T) {
			s, r, db := safetyStore(t)
			if mode == "retired" {
				if _, e := db.Exec("INSERT INTO _dispatch_admission_meta(key,value) VALUES(?,?)", retiredTestKey(r.SessionRef), "old-run"); e != nil {
					t.Fatal(e)
				}
			} else {
				_, e := db.Exec("INSERT INTO dispatch_admissions SELECT authority_scope,'other-key',operation_kind,input_digest,'other-provider','other-run',predecessor_run_id,placement,dispatched_at,frozen_request,session_ref FROM dispatch_admissions WHERE run_id=?", r.Run.RunID)
				if e != nil {
					t.Fatal(e)
				}
			}
			if _, e := s.Stamp(t.Context(), r, time.Now()); e == nil {
				t.Fatal("Stamp permitted unsafe session")
			}
			var count int
			if e := db.QueryRow("SELECT count(*) FROM dispatch_admissions WHERE dispatched_at IS NOT NULL").Scan(&count); e != nil || count != 0 {
				t.Fatalf("refusal mutated stamp: %d %v", count, e)
			}
		})
	}
}
