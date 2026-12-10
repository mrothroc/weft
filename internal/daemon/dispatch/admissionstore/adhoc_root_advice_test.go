package admissionstore

import (
	"os"
	"path/filepath"
	"testing"

	"wefthq.dev/weft/internal/daemon/adhoclease"
)

func TestDispatchRecordedRootAdvice(t *testing.T) {
	ctx := t.Context()
	parent := t.TempDir()
	recorded := filepath.Join(parent, "recorded")
	if err := os.Mkdir(recorded, 0700); err != nil {
		t.Fatal(err)
	}
	s := New(filepath.Join(parent, "daemon.db"))
	db, err := s.open(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	if _, err := db.Exec(`CREATE TABLE _dispatch_admission_meta (key TEXT PRIMARY KEY, value TEXT NOT NULL)`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO _dispatch_admission_meta (key,value) VALUES (?,?)`, adhoclease.AuthorityRootKey, recorded); err != nil {
		t.Fatal(err)
	}
	if got := s.RecordedAuthorityRootAdvice(ctx, filepath.Join(parent, "tried")); got != recorded {
		t.Fatalf("wanted recorded authority root, got %q", got)
	}
	if got := s.RecordedAuthorityRootAdvice(ctx, recorded); got != "" {
		t.Fatalf("matching root should not be advised: %q", got)
	}
	if err := os.Chmod(recorded, 0755); err != nil {
		t.Fatal(err)
	}
	if got := s.RecordedAuthorityRootAdvice(ctx, filepath.Join(parent, "tried")); got != "" {
		t.Fatalf("unsafe recorded root advised: %q", got)
	}
}
