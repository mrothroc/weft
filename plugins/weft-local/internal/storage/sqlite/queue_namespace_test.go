package sqlite

import (
	"errors"
	"testing"
)

func TestQueueNamespaceUsesExistingStoreIdentity(t *testing.T) {
	s := newTestStore(t)
	leaser := NewSQLiteTaskLeaser(s.DB(), "owner", []string{"codex", "engine"})
	id, err := leaser.DedupNamespaceID(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	var existing string
	if err = s.DB().QueryRow("SELECT value FROM _weft_meta WHERE key='adhoc_store_id'").Scan(&existing); err != nil {
		t.Fatal(err)
	}
	if id != "weft-local-sqlite:v1:"+existing {
		t.Fatal("invented another namespace")
	}
	again, err := NewSQLiteTaskLeaser(s.DB(), "another-owner", []string{"codex", "engine"}).DedupNamespaceID(t.Context())
	if err != nil || again != id {
		t.Fatal(again, err)
	}
	input := runQueueInput()
	input.ExpectedDedupNamespaceID = "wrong-namespace"
	if err = leaser.Enqueue(t.Context(), input); !errors.Is(err, ErrDedupNamespaceMismatch) {
		t.Fatalf("wrong namespace admitted: %v", err)
	}
	input.ExpectedDedupNamespaceID = id
	if err = leaser.Enqueue(t.Context(), input); err != nil {
		t.Fatal(err)
	}
	input.ExpectedDedupNamespaceID = "wrong-namespace"
	if err = leaser.Enqueue(t.Context(), input); !errors.Is(err, ErrDedupNamespaceMismatch) {
		t.Fatal("existing-key success bypassed namespace fence", err)
	}
	if _, err = s.DB().Exec("DELETE FROM _weft_meta WHERE key='adhoc_store_id'"); err != nil {
		t.Fatal(err)
	}
	if _, err = leaser.DedupNamespaceID(t.Context()); err == nil {
		t.Fatal("missing identity regenerated")
	}
}
