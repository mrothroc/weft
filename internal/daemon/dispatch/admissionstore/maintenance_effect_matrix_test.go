package admissionstore

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"
	"wefthq.dev/weft/internal/daemon/escalation"
	"wefthq.dev/weft/internal/sqliteguard"
)

func TestM0MigrationStoreEffectFenceMatrix(t *testing.T) {
	for _, kind := range []string{"preparation", "lifecycle", "history-open"} {
		t.Run(kind, func(t *testing.T) {
			s := New(filepath.Join(t.TempDir(), "daemon.db"))
			if err := s.Initialize(t.Context()); err != nil {
				t.Fatal(err)
			}
			if kind == "preparation" {
				if err := preparationPort(t, s).PrepareSession(t.Context(), "scope", "enqueue", "key", digest([]byte("input")), prepRequest(t, "owner"), time.Now()); err != nil {
					t.Fatal(err)
				}
			}
			effect := func() error { return nil }
			operation := func() error {
				switch kind {
				case "preparation":
					return s.WithPreparationLock(t.Context(), "owner", effect)
				case "lifecycle":
					return s.WithOccurrenceEffectLock(t.Context(), Record{Scope: "scope", Key: "key"}, effect)
				default:
					st, err := escalation.NewStore(s.path)
					if st != nil {
						_ = st.Close()
					}
					return err
				}
			}
			if err := operation(); err != nil {
				t.Fatal("unfenced control", err)
			}
			admissionMaintenance(t, s)
			before, err := os.ReadDir(filepath.Dir(s.path))
			if err != nil {
				t.Fatal(err)
			}
			var refusal *sqliteguard.MaintenanceError
			if err = operation(); !errors.As(err, &refusal) {
				t.Fatal("source effect crossed fence", err)
			}
			after, err := os.ReadDir(filepath.Dir(s.path))
			if err != nil {
				t.Fatal(err)
			}
			names := func(entries []os.DirEntry) []string {
				var out []string
				for _, entry := range entries {
					if entry.Name() != "daemon.db-wal" && entry.Name() != "daemon.db-shm" {
						out = append(out, entry.Name())
					}
				}
				return out
			}
			if !reflect.DeepEqual(names(before), names(after)) {
				t.Fatal("refusal created source attachment", names(before), names(after))
			}
		})
	}
}

func TestM0AdmissionModeSwitchPreservesBusyHandler(t *testing.T) {
	s := New(filepath.Join(t.TempDir(), "daemon.db"))
	db, err := s.open(t.Context(), true)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	var got int
	if err = db.QueryRow(`PRAGMA busy_timeout`).Scan(&got); err != nil || got != 5000 {
		t.Fatal("mode switch lost busy handler", got, err)
	}
}

func TestM0LifecycleMissingSourceDoesNotCreate(t *testing.T) {
	path := filepath.Join(t.TempDir(), "missing", "daemon.db")
	s := New(path)
	if err := s.WithOccurrenceEffectLock(t.Context(), Record{Scope: "scope", Key: "key"}, func() error { return nil }); err == nil {
		t.Fatal("missing source admitted an effect")
	}
	if _, err := os.Stat(filepath.Dir(path)); !os.IsNotExist(err) {
		t.Fatal("missing-source refusal created state", err)
	}
}
