package sqlite

import (
	"context"
	"testing"
	"time"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	"wefthq.dev/weft/plugins/weft-local/internal/testutil/poolidentity"
)

func TestLeaseMutationTransactionRefusesStaleAuthority(t *testing.T) {
	s := newTestStore(t)
	l := NewSQLiteTaskLeaserWithProjectRoot(s.DB(), "holder", "/root", []string{"codex", "engine"})
	now := time.Now().UTC()
	if err := l.ConfigureLeaseClock(time.Minute, func() time.Time { return now }); err != nil {
		t.Fatal(err)
	}
	if err := l.Enqueue(t.Context(), QueueTaskRecord{AdmissionKey: poolidentity.Key(), Run: poolidentity.Admission(), TaskID: "task", ProjectRoot: "/root", RawPayload: []byte(`{"required_engine":"engine"}`)}); err != nil {
		t.Fatal(err)
	}
	grant, err := l.LeaseTask(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	ref := executor.LeaseRef{Token: grant.RowID, Generation: grant.LeaseGeneration}
	ctx := executor.WithLeaseBinding(context.Background(), executor.LeaseBinding{TaskID: "task", ExecutionID: "execution", Lease: ref})
	if _, err = s.DB().Exec(`UPDATE task_queue SET lease_generation=2`); err != nil {
		t.Fatal(err)
	}
	called := false
	err = l.WithLeaseMutation(ctx, s, false, func(context.Context, storage.Store) error { called = true; return nil })
	if err == nil || called {
		t.Fatal("stale authority admitted a transactional mutation")
	}
}
