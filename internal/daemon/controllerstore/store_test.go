package controllerstore

import (
	"path/filepath"
	"testing"
	"time"

	"wefthq.dev/weft/core/entity"
	"wefthq.dev/weft/internal/daemon/runstate"
)

var (
	subject = entity.Ref{Kind: "example", ID: "one"}
	now     = time.Date(2027, 1, 1, 23, 59, 0, 0, time.UTC)
)

func locator(t *testing.T) string { return filepath.Join(t.TempDir(), ".weft", "daemon.db") }

func openStore(t *testing.T, path string) *Store {
	t.Helper()
	s, err := Open(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := s.Close(); err != nil {
			t.Error(err)
		}
	})
	return s
}

func TestOpenRefusesMissingLedgerOrUnknownVersion(t *testing.T) {
	for _, statement := range []string{"DROP TABLE controller_admissions", "UPDATE _controller_meta SET version=2"} {
		path := locator(t)
		s := openStore(t, path)
		reserve(t, s, "a", time.Hour, now, Reserved)
		if _, err := s.db.ExecContext(t.Context(), statement); err != nil {
			t.Fatal(err)
		}
		if err := s.Close(); err != nil {
			t.Fatal(err)
		}
		if reopened, err := Open(t.Context(), path); err == nil {
			_ = reopened.Close()
			t.Errorf("accepted schema after %s", statement)
		}
	}
}

func TestOpenEmptyAndExistingDaemonDBIdempotently(t *testing.T) {
	for _, existing := range []bool{false, true} {
		path := locator(t)
		if existing {
			if err := runstate.New(path).Initialize(t.Context()); err != nil {
				t.Fatal(err)
			}
		}
		s := openStore(t, path)
		if err := s.Close(); err != nil {
			t.Fatal(err)
		}
		openStore(t, path)
		if err := runstate.New(path).Initialize(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
}
