package admissionstore

import (
	"database/sql"
	"errors"
	"path/filepath"
	"testing"
	"time"
)

func TestRetiredMarkersMigrateToPermanentJournalFences(t *testing.T) {
	for _, rollback := range []bool{false, true} {
		t.Run(map[bool]string{false: "upgrade", true: "rollback"}[rollback], func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "daemon.db")
			db, e := sql.Open("sqlite", path)
			if e != nil {
				t.Fatal(e)
			}
			defer func() { _ = db.Close() }()
			// The C9 shape deliberately has no journal version or evidence rows.
			if _, e = db.Exec(schema); e != nil {
				t.Fatal(e)
			}
			if _, e = db.Exec("INSERT INTO _dispatch_admission_meta VALUES('schema_version','2'),('unrelated','preserved'),(?,?)", retiredTestKey("retired-session"), "retired-run"); e != nil {
				t.Fatal(e)
			}
			if rollback {
				if _, e = db.Exec(submissionSchema); e != nil {
					t.Fatal(e)
				}
				if _, e = db.Exec("CREATE TRIGGER reject_fence BEFORE INSERT ON dispatch_admission_session_fences BEGIN SELECT RAISE(ABORT,'migration interrupted'); END"); e != nil {
					t.Fatal(e)
				}
			}
			s := New(path)
			c := candidate()
			c.SessionRef = "fresh-session"
			_, _, e = s.Resolve(t.Context(), c, func() string { return "fresh-run" })
			if rollback {
				if e == nil {
					t.Fatal("migration fault ignored")
				}
				var n int
				if e = db.QueryRow("SELECT count(*) FROM _dispatch_admission_meta WHERE key=?", retiredTestKey("retired-session")).Scan(&n); e != nil || n != 1 {
					t.Fatal("marker lost on rollback", n, e)
				}
				if _, e = db.Exec("DROP TRIGGER reject_fence"); e != nil {
					t.Fatal(e)
				}
				if _, _, e = s.Resolve(t.Context(), c, func() string { return "fresh-run" }); e != nil {
					t.Fatal(e)
				}
			} else if e != nil {
				t.Fatal(e)
			}
			var n int
			if e = db.QueryRow("SELECT count(*) FROM _dispatch_admission_meta WHERE key LIKE 'retired_session:%'").Scan(&n); e != nil || n != 0 {
				t.Fatal(n, e)
			}
			var value string
			if e = db.QueryRow("SELECT value FROM _dispatch_admission_meta WHERE key='unrelated'").Scan(&value); e != nil || value != "preserved" {
				t.Fatal(value, e)
			}
			c.Key = "retired-attempt"
			c.SessionRef = "retired-session"
			for i := 0; i < 2; i++ {
				if _, _, e = New(path).Resolve(t.Context(), c, func() string { t.Fatal("minted retired identity"); return "bad" }); !errors.Is(e, ErrRetiredSession) {
					t.Fatal("retired marker no longer fenced", e)
				}
			}
		})
	}
}
func TestLegacyJournalRowsRefuseAutomaticReplay(t *testing.T) {
	s, r := journalFixture(t)
	db, e := sql.Open("sqlite", s.path)
	if e != nil {
		t.Fatal(e)
	}
	defer func() { _ = db.Close() }()
	// Model a pre-journal admission preserved by the production upgrade.
	if _, e = db.Exec("DELETE FROM dispatch_enqueue_submissions"); e != nil {
		t.Fatal(e)
	}
	if _, e = New(s.path).ReadSubmission(t.Context(), r); !errors.Is(e, ErrLegacy) {
		t.Fatal(e)
	}
	if _, e = New(s.path).BeginSubmission(t.Context(), r, DedupContract, "ledger", time.Now(), nil); !errors.Is(e, ErrLegacy) {
		t.Fatal("legacy intent allowed", e)
	}
	var n int
	if e = db.QueryRow("SELECT count(*) FROM dispatch_enqueue_attempts").Scan(&n); e != nil || n != 0 {
		t.Fatal(n, e)
	}
}
func TestRecoveryGenerationFencesStaleEffectGrant(t *testing.T) {
	s, r := journalFixture(t)
	if _, e := s.SealUnused(t.Context(), r); e != nil {
		t.Fatal(e)
	}
	if _, _, e := s.GrantEffect(t.Context(), r, 0, "abandon", []byte(`{}`)); e != nil {
		t.Fatal(e)
	}
	sel := RecoverySelector{Key: r.Key, RunID: r.Run.RunID}
	v, e := s.InspectRecovery(t.Context(), sel, "inspector")
	if e != nil {
		t.Fatal(e)
	}
	if _, e = s.BeginRecovery(t.Context(), sel, "operator", v.Plan); e != nil {
		t.Fatal(e)
	}
	if _, own, e := s.GrantEffect(t.Context(), r, 0, "abandon", []byte(`{}`)); !errors.Is(e, ErrRecovery) || own {
		t.Fatalf("stale grant: %v %v", own, e)
	}
}
