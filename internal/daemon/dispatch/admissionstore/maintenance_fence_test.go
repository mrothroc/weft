package admissionstore

import (
	"database/sql"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"wefthq.dev/weft/internal/daemon/escalation"
	"wefthq.dev/weft/internal/sqliteguard"
)

func admissionMaintenance(t *testing.T, s *Store) {
	t.Helper()
	owner, err := escalation.NewStore(s.path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if e := owner.Close(); e != nil {
			t.Error(e)
		}
	}()
	mappings := []sqliteguard.Mapping{{SourceIdentity: "source", SourceRoot: filepath.Dir(s.path), ProviderNamespace: "owner", RepoRoot: filepath.Dir(s.path)}}
	digest, err := sqliteguard.MappingDigest(mappings)
	if err != nil {
		t.Fatal(err)
	}
	_, err = owner.MigrationOwner().Begin(t.Context(), sqliteguard.Plan{ID: "maintenance-session", SourceFingerprint: strings.Repeat("a", 64), MappingDigest: digest, ProviderNamespace: "owner", RepoRoot: filepath.Dir(s.path), Mappings: mappings})
	if err != nil {
		t.Fatal(err)
	}
}

func TestAdmissionMaintenanceFenceBeforeMutation(t *testing.T) {
	s := New(filepath.Join(t.TempDir(), "daemon.db"))
	r, _, err := s.Resolve(t.Context(), candidate(), func() string { return "original-run" })
	if err != nil {
		t.Fatal(err)
	}
	admissionMaintenance(t, s)
	minted := false
	next := candidate()
	next.Key = "new-key"
	next.SessionRef = "new-session"
	_, _, err = s.Resolve(t.Context(), next, func() string { minted = true; return "new-run" })
	var blocked *sqliteguard.MaintenanceError
	if !errors.As(err, &blocked) || !strings.Contains(err.Error(), "maintenance-session") || minted {
		t.Fatalf("writer did not refuse before mint: minted=%v err=%v", minted, err)
	}
	if _, err = s.Lookup(t.Context(), candidate().Scope, r.Kind, r.Key, r.Digest); err != nil {
		t.Fatal("historical read unavailable", err)
	}
}

func TestAdmissionMaintenanceBootstrapBeforeMutation(t *testing.T) {
	s := New(filepath.Join(t.TempDir(), "daemon.db"))
	admissionMaintenance(t, s)
	err := s.Initialize(t.Context())
	var blocked *sqliteguard.MaintenanceError
	if !errors.As(err, &blocked) {
		t.Fatalf("fenced bootstrap initialized: %v", err)
	}
	db, e := sql.Open("sqlite", s.path)
	if e != nil {
		t.Fatal(e)
	}
	defer func() {
		if e := db.Close(); e != nil {
			t.Error(e)
		}
	}()
	var count int
	if e = db.QueryRow(`SELECT count(*) FROM sqlite_master WHERE name='dispatch_admissions'`).Scan(&count); e != nil || count != 0 {
		t.Fatalf("bootstrap changed schema: %d %v", count, e)
	}
}

func TestEnableWALRespectsMaintenanceOwner(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	s := New(filepath.Join(dir, "daemon.db"))
	admissionMaintenance(t, s)
	db, err := sql.Open("sqlite", s.path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	var mode string
	if err := db.QueryRow("PRAGMA main.journal_mode=DELETE").Scan(&mode); err != nil || mode != "delete" {
		t.Fatalf("fixture journal mode = %q, %v", mode, err)
	}

	got, err := s.EnableWAL(t.Context())
	var blocked *sqliteguard.MaintenanceError
	if got != "" || !errors.As(err, &blocked) || blocked.Reason != "writer_blocked" {
		t.Fatalf("enable WAL under maintenance = %q, %v, want writer_blocked", got, err)
	}
	if err := db.QueryRow("PRAGMA main.journal_mode").Scan(&mode); err != nil || mode != "delete" {
		t.Fatalf("maintenance refusal changed journal mode to %q, %v", mode, err)
	}
}
