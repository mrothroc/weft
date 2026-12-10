package sqlite

import (
	"context"
	"errors"
	"testing"

	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

// An audited tmpdir discard may retire a legacy grant's own completion lock,
// but never a lock the core pool owns: a task with an adopted pool row keeps its
// lock until the core settles and releases it by exact receipt.
func TestDiscardAuthorityRefusesCorePoolOwnedLock(t *testing.T) {
	for _, arm := range []struct {
		name   string
		retire func(context.Context, storage.Store, CompletionLock) error
	}{
		{"clear", func(ctx context.Context, s storage.Store, want CompletionLock) error {
			return ClearCompletionLock(ctx, s, want, true, false)
		}},
		{"retire", func(ctx context.Context, s storage.Store, want CompletionLock) error {
			return RetireCompletionLock(ctx, s, want)
		}},
	} {
		t.Run(arm.name, func(t *testing.T) {
			f := newCompletionFixture(t, "leased", 3)
			ctx := context.WithValue(t.Context(), tmpdirDiscardLockKey{}, tmpdirDiscardGrant{queueID: f.old.QueueID, generation: f.old.Generation})
			if _, err := f.store.DB().Exec(`INSERT INTO dispatch_pool_adoptions(row_key,task_id,run_id,acceptance_effect_id,phase)
				VALUES('row',?,'run','effect','adopted')`, f.old.TaskID); err != nil {
				t.Fatal(err)
			}
			err := f.store.WithTx(ctx, func(s storage.Store) error { return arm.retire(ctx, s, f.old) })
			var refusal *PoolRefusalError
			if !errors.As(err, &refusal) {
				t.Fatalf("discard retired a core-owned lock: %v", err)
			}
			var lock *CompletionLock
			err = f.store.WithTx(t.Context(), func(s storage.Store) (e error) {
				lock, e = ReadCompletionLock(t.Context(), s, f.old.TaskID)
				return e
			})
			if err != nil || lock == nil || *lock != f.old {
				t.Fatalf("core-owned lock changed: %+v %v", lock, err)
			}

			// Control: once the adoption is closed the pool refusal no longer applies.
			if _, err := f.store.DB().Exec(`UPDATE dispatch_pool_adoptions SET phase='closed' WHERE row_key='row'`); err != nil {
				t.Fatal(err)
			}
			err = f.store.WithTx(ctx, func(s storage.Store) error { return arm.retire(ctx, s, f.old) })
			if errors.As(err, &refusal) {
				t.Fatalf("closed adoption still refused the lock: %v", err)
			}
		})
	}
}
