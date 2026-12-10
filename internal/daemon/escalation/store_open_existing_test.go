package escalation

import (
	"net/url"
	"os"
	"path/filepath"
	"testing"
	"wefthq.dev/weft/internal/daemon/sqliteuri"
)

func TestOpenExistingStoreNeverCreates(t *testing.T) {
	for _, parentAbsent := range []bool{false, true} {
		t.Run(map[bool]string{false: "existing-parent", true: "absent-parent"}[parentAbsent], func(t *testing.T) {
			dir := t.TempDir()
			if parentAbsent {
				dir = filepath.Join(dir, "missing")
			}
			path := filepath.Join(dir, "daemon.db")
			if s, err := openExistingStore(path); err == nil {
				_ = s.Close()
				t.Fatal("opened absent file")
			}
			assertNoEscalationArtifacts(t, path, parentAbsent)
		})
	}
	// Positive control: the ordinary writer is allowed to create the same absent file.
	path := filepath.Join(t.TempDir(), "daemon.db")
	s, err := NewStore(path)
	if err != nil {
		t.Fatal(err)
	}
	_ = s.Close()
	if _, err = os.Stat(path); err != nil {
		t.Fatal(err)
	}
}

func TestOpenExistingStoreEscapesPathAndReadsWAL(t *testing.T) {
	path := filepath.Join(t.TempDir(), "literal ? # 雪.db")
	uri := url.URL{Scheme: "file", Path: filepath.ToSlash(path)}
	writer, err := NewStore(uri.String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = writer.Close() })
	esc, err := writer.CreateEscalation(t.Context(), &Escalation{TaskID: "task", Question: "Continue?"})
	if err != nil {
		t.Fatal(err)
	}
	reader, err := openExistingStore(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = reader.Close() })
	rows, err := reader.ListPendingEscalations(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0].ID != esc.ID {
		t.Fatalf("WAL row missing: %v", rows)
	}
	entries, err := os.ReadDir(filepath.Dir(path))
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if e.Name() != filepath.Base(path) && e.Name() != filepath.Base(path)+"-wal" && e.Name() != filepath.Base(path)+"-shm" {
			t.Fatalf("misinterpreted URI: %s", e.Name())
		}
	}
}

func TestOpenExistingStoreCorruptionIsError(t *testing.T) {
	path := filepath.Join(t.TempDir(), "daemon.db")
	if err := os.WriteFile(path, []byte("not sqlite"), 0600); err != nil {
		t.Fatal(err)
	}
	if s, err := openExistingStore(path); err == nil {
		_ = s.Close()
		t.Fatal("corruption swallowed")
	}
}

func TestExistingStoreURIKeepsDriveLetterInPath(t *testing.T) {
	for in, want := range map[string]string{
		"/var/p/.weft/daemon.db":   "file:///var/p/.weft/daemon.db?mode=rw",
		"C:/p/.weft/daemon.db":     "file:///C:/p/.weft/daemon.db?mode=rw",
		"/tmp/a b/.weft/daemon.db": "file:///tmp/a%20b/.weft/daemon.db?mode=rw",
	} {
		if got := sqliteuri.File(in, "mode=rw"); got != want {
			t.Errorf("existingStoreURI(%q) = %q, want %q", in, got, want)
		}
	}
}
