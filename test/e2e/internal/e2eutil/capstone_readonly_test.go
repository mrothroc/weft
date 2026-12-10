package e2eutil

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"wefthq.dev/weft/internal/daemon/escalation"
)

func TestOpenCapstoneDBReadOnlyDoesNotCreateMissingFile(t *testing.T) {
	t.Run("owner schema counts", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "daemon.db")
		store, err := escalation.NewStore(path)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = store.Close() })
		db := OpenCapstoneDBReadOnly(t, path)
		WaitCapstoneEscalationCount(t, db, "task", 0, time.Second)
		for range 2 {
			if _, err := store.CreateEscalation(t.Context(), &escalation.Escalation{TaskID: "task", Question: "question"}); err != nil {
				t.Fatal(err)
			}
		}
		WaitCapstoneEscalationCount(t, db, "task", 2, time.Second)
	})
	path := filepath.Join(t.TempDir(), "daemon.db")
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("precondition: stat(%s) err=%v, want IsNotExist", path, err)
	}

	// Opening and querying an absent database must leave the disk untouched:
	// this opener is what a test uses to wait for a store the PLUGIN creates.
	db := OpenCapstoneDBReadOnly(t, path)
	var count int
	if err := db.QueryRow("SELECT count(*) FROM " + EscalationHistoryTable + "").Scan(&count); err == nil {
		t.Fatalf("reading an absent database succeeded, count=%d; want an error", count)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("read-only opener created %s: stat err=%v, want IsNotExist", path, err)
	}
}
