package adhoclease

import (
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"wefthq.dev/weft/internal/sqliteguard"
	"wefthq.dev/weft/internal/testutil/adhoclegacy"
)

func TestM0WitnessOnlyRecoveryHonorsFence(t *testing.T) {
	w, db, root := newContinuityFixture(t)
	previous, err := w.readDB(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	target, err := w.next(previous, "issue")
	if err != nil {
		t.Fatal(err)
	}
	prepared := continuityRecord{Version: 1, State: "prepared", Head: previous, Target: &target}
	if err = w.save(prepared); err != nil {
		t.Fatal(err)
	}
	bootstrapMaintenance(t, filepath.Join(root, "daemon.db"))
	if _, err = db.Exec("PRAGMA query_only=ON"); err != nil {
		t.Fatal(err)
	}
	called := false
	err = sourceWitnessRecovery(t.Context(), db, func() error { called = true; return nil })
	var direct *sqliteguard.MaintenanceError
	if !errors.As(err, &direct) || direct.SessionID != "bootstrap-session" || called {
		t.Fatalf("read-only recovery admission escaped fence: called=%v err=%v", called, err)
	}
	err = w.Check(t.Context())
	var refusal *sqliteguard.MaintenanceError
	if !errors.As(err, &refusal) || refusal.SessionID != "bootstrap-session" {
		t.Fatalf("recovery escaped fence: %v", err)
	}
	retained, err := w.load()
	if err != nil || retained.State != "prepared" || retained.Head != previous || retained.Target == nil || *retained.Target != target {
		t.Fatalf("fenced recovery changed witness: %+v/%v", retained, err)
	}
}

func TestM0EnrollmentResumeRequiresOriginalOwnerEvidence(t *testing.T) {
	for _, change := range []string{"none", "operator", "source", "issuer"} {
		t.Run(change, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "daemon.db")
			adhoclegacy.CreateJournal(t, path)
			db, err := sql.Open("sqlite", path)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if err := db.Close(); err != nil {
					t.Error(err)
				}
			})
			s := &Store{db: db, authorityID: "legacy-authority", now: time.Now}
			original, _, err := prepareTestEnrollment(t, s, path)
			if err != nil {
				t.Fatal(err)
			}
			record := original
			switch change {
			case "operator":
				record.OperatorID = strconv.Itoa(os.Geteuid() + 1)
			case "source":
				record.AttachmentDigest = "foreign-source"
			case "issuer":
				record.IssuerID = "foreign-issuer"
			}
			raw, err := json.Marshal(record)
			if err != nil {
				t.Fatal(err)
			}
			if _, err = db.Exec("UPDATE _dispatch_admission_meta SET value=? WHERE key='adhoc_enrollment'", raw); err != nil {
				t.Fatal(err)
			}
			resumed, err := s.validateIssuerResume(t.Context(), path)
			if change == "none" {
				if err != nil || resumed == nil || *resumed != original {
					t.Fatalf("original receipt not retained: %+v/%v", resumed, err)
				}
			} else if err == nil || resumed != nil {
				t.Fatalf("unproven %s admitted: %+v/%v", change, resumed, err)
			}
		})
	}
}
