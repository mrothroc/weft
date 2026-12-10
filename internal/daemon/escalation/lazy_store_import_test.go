package escalation

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func assertNoEscalationArtifacts(t *testing.T, path string, parentAbsent bool) {
	t.Helper()
	paths := []string{path, path + "-wal", path + "-shm", path + ".lock"}
	if parentAbsent {
		paths = append(paths, filepath.Dir(path))
	}
	for _, name := range paths {
		if _, err := os.Stat(name); !os.IsNotExist(err) {
			t.Fatalf("unexpected artifact %s: %v", name, err)
		}
	}
}

func TestLazyStoreColdReadPaths(t *testing.T) {
	s, path := coldLazyStore(t)
	checks := []struct {
		name string
		call func() error
	}{
		{"pending", func() error { _, err := s.ListPendingEscalations(t.Context()); return err }},
		{"all", func() error {
			rows, err := s.ListAllEscalationsLimited(t.Context(), 1)
			if len(rows) != 0 {
				t.Fatal(rows)
			}
			return err
		}},
		{"count", func() error { _, err := s.CountPendingEscalations(t.Context()); return err }},
		{"resolve", func() error {
			_, err := s.ResolveEscalation(t.Context(), "missing", "answer", "operator")
			if !errors.Is(err, ErrNotFound) {
				t.Fatalf("resolve: %v", err)
			}
			return nil
		}},
		{"close", s.Close},
	}
	for _, check := range checks {
		t.Run(check.name, func(t *testing.T) {
			if err := check.call(); err != nil {
				t.Fatal(err)
			}
			assertNoEscalationArtifacts(t, path, true)
		})
	}
}

func TestLazyStoreImportTransaction(t *testing.T) {
	for _, commit := range []bool{false, true} {
		t.Run(map[bool]string{false: "rollback", true: "commit"}[commit], func(t *testing.T) {
			s, path := coldLazyStore(t)
			t.Cleanup(func() { _ = s.Close() })
			tx, err := s.BeginImportTx(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			created := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
			if _, err = tx.InsertEscalation(t.Context(), &Escalation{ID: "imported", TaskID: "task", Question: "Continue?", CreatedAt: created}); err != nil {
				t.Fatal(err)
			}
			if commit {
				err = tx.Commit()
			} else {
				err = tx.Rollback()
			}
			if err != nil {
				t.Fatal(err)
			}
			rows, err := s.ListAllEscalationsLimited(t.Context(), 1)
			if err != nil {
				t.Fatal(err)
			}
			want := 0
			if commit {
				want = 1
			}
			if len(rows) != want {
				t.Fatalf("rows=%v", rows)
			}
			if commit && (rows[0].ID != "imported" || !rows[0].CreatedAt.Equal(created)) {
				t.Fatal(rows[0])
			}
			if s.OpenCount() != 1 {
				t.Fatal("must reuse import opener")
			}
			if _, err = os.Stat(path); err != nil {
				t.Fatal(err)
			}
			if err = s.Close(); err != nil {
				t.Fatal(err)
			}
			if _, err = s.BeginImportTx(t.Context()); !errors.Is(err, ErrStoreClosed) {
				t.Fatalf("closed import: %v", err)
			}
			if _, err = s.ListAllEscalationsLimited(t.Context(), 1); !errors.Is(err, ErrStoreClosed) {
				t.Fatalf("closed list: %v", err)
			}
		})
	}
}

func TestLazyStoreImportRetriesFailedOpen(t *testing.T) {
	s, path := coldLazyStore(t)
	t.Cleanup(func() { _ = s.Close() })
	if err := os.MkdirAll(path, 0755); err != nil {
		t.Fatal(err)
	}
	if _, err := s.BeginImportTx(t.Context()); err == nil {
		t.Fatal("opened directory")
	}
	if s.OpenCount() != 0 {
		t.Fatal("latched failure")
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	tx, err := s.BeginImportTx(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if err = tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	if s.OpenCount() != 1 {
		t.Fatal("retry failed")
	}
}
