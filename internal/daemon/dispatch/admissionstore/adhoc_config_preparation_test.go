package admissionstore

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"wefthq.dev/weft/internal/daemon/adhoclease"
	"wefthq.dev/weft/internal/testutil/adhoclegacy"
	"wefthq.dev/weft/internal/worker/runtimepath"
)

func TestAdhocConfigExistingParentDoesNotPrepareEnrollment(t *testing.T) {
	project, pathErr := filepath.EvalSymlinks(t.TempDir())
	if pathErr != nil {
		t.Fatal(pathErr)
	}
	path := filepath.Join(project, "daemon.db")
	adhoclegacy.CreateJournal(t, path)
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	authority := filepath.Join(base, "authority")
	if err = os.Mkdir(authority, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(authority, 0700); err != nil {
		t.Fatal(err)
	}
	inputs := runtimepath.Inputs{AuthorityDir: authority, RuntimeDir: filepath.Join(base, "runtime"), Home: base, TempDir: base}
	layout, err := inputs.Layout()
	if err != nil {
		t.Fatal(err)
	}
	s := New(path)
	cfg, err := s.AdhocConfig(t.Context(), layout, inputs)
	if err != nil {
		t.Fatal(err)
	}
	db, err := s.open(t.Context(), false)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := db.Close(); err != nil {
			t.Error(err)
		}
	}()
	var count int
	if err = db.QueryRow(`SELECT count(*) FROM _dispatch_admission_meta WHERE key='adhoc_enrollment'`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatal("configuration created pending enrollment without creation")
	}
	eligible, err := adhoclease.EnrollmentEligible(t.Context(), cfg)
	if err != nil || !eligible {
		t.Fatalf("configuration left store ENROLLING: eligible=%v err=%v", eligible, err)
	}
}

func TestAdhocEnrollmentInconsistentDirectoryDoesNotPrepare(t *testing.T) {
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	inputs := runtimepath.Inputs{AuthorityDir: filepath.Join(base, "authority"), RuntimeDir: filepath.Join(base, "runtime"), Home: base, TempDir: base}
	if err = os.Mkdir(inputs.AuthorityDir, 0700); err != nil {
		t.Fatal(err)
	}
	layout, err := inputs.Layout()
	if err != nil {
		t.Fatal(err)
	}
	project, pathErr := filepath.EvalSymlinks(t.TempDir())
	if pathErr != nil {
		t.Fatal(pathErr)
	}
	path := filepath.Join(project, "daemon.db")
	adhoclegacy.CreateJournal(t, path)
	s := New(path)
	cfg, err := s.AdhocConfig(t.Context(), layout, inputs)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.Mkdir(cfg.IssuerDirectory, 0700); err != nil {
		t.Fatal(err)
	}
	_, err = s.EnrollAdhocAuthority(t.Context(), layout, inputs, false)
	var state interface{ EnrollmentState() string }
	if !errors.As(err, &state) || state.EnrollmentState() != "inconsistent witness" {
		t.Fatalf("inconsistent directory became pending enrollment: %v", err)
	}
	db, err := s.open(t.Context(), false)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if e := db.Close(); e != nil {
			t.Error(e)
		}
	}()
	var count int
	if err = db.QueryRow(`SELECT count(*) FROM _dispatch_admission_meta WHERE key='adhoc_enrollment'`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatal("inconsistent directory retained enrollment without creation")
	}
}
