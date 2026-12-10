package tasks

import (
	"context"
	"testing"
	"time"
)

// BenchmarkClaim measures shared-handler claim against the in-memory store.
// The DI overhead is the only thing this benchmark isolates — real adapters
// add their own HTTP/SQL cost on top. Use this to validate that the
// shared-handler indirection does NOT add 20%+ overhead relative to a
// direct call into the same store. Target: ≤ baseline +20%.
func BenchmarkClaim(b *testing.B) {
	store := newFakeStore()
	store.seed(Task{ID: "t1", Status: StatusTodo, UpdatedAt: time.Now()})
	h := buildHandler(store, nullAuthorizer{}, nil)
	ctx := context.Background()

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		// reset to todo each iteration
		t1 := Task{ID: "t1", Status: StatusTodo, UpdatedAt: time.Now()}
		store.seed(t1)

		_, _ = h.Claim(ctx, "t1", Actor{AgentID: "agentA"})
	}
}

// BenchmarkComplete measures shared-handler complete against the in-memory
// store with the task pre-positioned in in_progress + claimed_by=agentA.
func BenchmarkComplete(b *testing.B) {
	store := newFakeStore()
	h := buildHandler(store, nullAuthorizer{}, nil)
	ctx := context.Background()

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		t1 := Task{ID: "t1", Status: StatusInProgress, ClaimedBy: "agentA", UpdatedAt: time.Now()}
		store.seed(t1)
		_, _ = h.Complete(ctx, "t1", "done", Actor{AgentID: "agentA"})
	}
}

// BenchmarkDirectStoreWrite is the baseline: same UpdateLifecycle call
// without going through the shared handler at all. The DI overhead is
// the delta between this and BenchmarkClaim/BenchmarkComplete.
func BenchmarkDirectStoreWrite(b *testing.B) {
	store := newFakeStore()
	ctx := context.Background()
	status := StatusClaimed
	agent := "agentA"
	now := time.Now()
	nowPtr := &now

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		t1 := Task{ID: "t1", Status: StatusTodo, UpdatedAt: now}
		store.seed(t1)
		_, _ = store.UpdateLifecycle(ctx, "t1", LifecyclePatch{
			Status:            &status,
			ClaimedBy:         &agent,
			AssignedTo:        &agent,
			ClaimedAt:         TimePatch{Set: true, Value: nowPtr},
			ExpectedUpdatedAt: &now,
		})
	}
}
