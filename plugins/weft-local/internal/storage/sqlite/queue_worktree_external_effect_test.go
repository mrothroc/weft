package sqlite

import (
	"context"
	"testing"

	"wefthq.dev/weft/core/executor"
)

func TestPruneWorktreeExternalEffectHold(t *testing.T) {
	for _, status := range []string{"pending", "violation", "unchanged"} {
		t.Run(status, func(t *testing.T) {
			s, r, now := pruneQueueFixture(t)
			if _, err := s.DB().Exec(`DELETE FROM task_queue`); err != nil {
				t.Fatal(err)
			}
			r.RecoveryDisposition = executor.WorktreeCleanupReady
			r.ExternalEffect = &executor.ExternalEffectRecord{Status: status}
			calls := 0
			reason, removed, err := PruneWorktree(t.Context(), s, r, r.SourceRoot, now, func(context.Context) (bool, error) { return true, nil }, func(context.Context) error { calls++; return nil })
			want := status == "unchanged"
			if err != nil || removed != want || (calls == 1) != want {
				t.Fatalf("status=%s reason=%s removed=%v calls=%d err=%v", status, reason, removed, calls, err)
			}
		})
	}
}
