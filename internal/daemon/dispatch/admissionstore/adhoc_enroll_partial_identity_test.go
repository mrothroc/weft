package admissionstore

import (
	"bytes"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"wefthq.dev/weft/internal/worker/runtimepath"
)

func TestAdhocEnrollmentPartialIdentityKeepsRecoveryClassification(t *testing.T) {
	for _, state := range []string{"rolled_back_identity", "missing_version", "missing_identity"} {
		t.Run(state, func(t *testing.T) {
			base, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			project := filepath.Join(base, "project")
			if err = os.Mkdir(project, 0700); err != nil {
				t.Fatal(err)
			}
			inputs := runtimepath.Inputs{Home: base, TempDir: filepath.Dir(base), AuthorityDir: filepath.Join(base, "authority"), RuntimeDir: filepath.Join(base, "runtime")}
			if err = os.Mkdir(inputs.AuthorityDir, 0700); err != nil {
				t.Fatal(err)
			}
			layout, err := inputs.Layout()
			if err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(project, "daemon.db")
			s := New(path)
			if state == "rolled_back_identity" {
				stop := errors.New("stop before identity commit")
				err = s.immediate(t.Context(), func(conn *sql.Conn) error {
					if e := initialize(t.Context(), conn, path); e != nil {
						return e
					}
					return stop
				})
				if !errors.Is(err, stop) {
					t.Fatal(err)
				}
			} else {
				db, err := s.open(t.Context(), true)
				if err != nil {
					t.Fatal(err)
				}
				_, err = db.Exec(schema)
				if err == nil && state == "missing_identity" {
					_, err = db.Exec(`INSERT INTO _dispatch_admission_meta(key,value) VALUES('schema_version',?)`, schemaVersion)
				}
				if err = errors.Join(err, db.Close()); err != nil {
					t.Fatal(err)
				}
			}
			if state == "rolled_back_identity" {
				first, err := s.EnrollAdhocAuthority(t.Context(), layout, inputs, false)
				if err != nil {
					t.Fatalf("abandoned empty journal must heal: %v", err)
				}
				second, err := s.EnrollAdhocAuthority(t.Context(), layout, inputs, false)
				if err != nil || first != second || first.IssuerID == "" || first.IssuerEpoch == "" {
					t.Fatalf("healed journal identity changed: first=%+v second=%+v err=%v", first, second, err)
				}
				return
			}
			before, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			info, err := os.Stat(path)
			if err != nil {
				t.Fatal(err)
			}
			for _, rotate := range []bool{false, true} {
				_, err = s.EnrollAdhocAuthority(t.Context(), layout, inputs, rotate)
				var kind interface{ ErrorKind() string }
				if !errors.As(err, &kind) || kind.ErrorKind() != "adhoc_enrollment_recovery_required" {
					t.Fatalf("partial identity lost recovery classification: rotate=%v err=%v", rotate, err)
				}
				after, e := os.ReadFile(path)
				if e != nil {
					t.Fatal(e)
				}
				current, e := os.Stat(path)
				if e != nil {
					t.Fatal(e)
				}
				if !bytes.Equal(before, after) || current.Mode() != info.Mode() || !current.ModTime().Equal(info.ModTime()) {
					t.Fatal("partial identity refusal changed source")
				}
				entries, e := os.ReadDir(inputs.AuthorityDir)
				if e != nil || len(entries) != 0 {
					t.Fatalf("partial identity refusal allocated authority: %v %v", entries, e)
				}
				if _, e = os.Lstat(inputs.RuntimeDir); !errors.Is(e, os.ErrNotExist) {
					t.Fatalf("partial identity refusal allocated runtime: %v", e)
				}
			}
		})
	}
}
