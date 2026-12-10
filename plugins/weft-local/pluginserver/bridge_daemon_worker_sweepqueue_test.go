package pluginserver

import (
	"context"
	"testing"
	"time"

	"wefthq.dev/weft/core/timefmt"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
)

// TestDaemonWorker_TerminalSweepQueueSentinelSilence pins the other half of
// sweepQueue's contract. The generic-store-failure half (an INTERNAL naming the
// terminal queue write, with the guarded terminal transaction rolled back) is
// TestTerminalQueueFailureRollsBackTaskOutcome in
// bridge_daemon_terminal_atomic_test.go. This test covers the two lease-terminal
// sentinels, which are idempotent no-ops, not failures:
//
//   - ErrQueueLeaseNotFound: the leaser no longer tracks the token (it did not
//     lease this row, e.g. after a restart rehydrated a grant). The escalation
//     pause terminalizes the row inside the same transaction as the task write,
//     so the sweep's UPDATE matches zero rows while the token is untracked.
//   - ErrQueueLeaseExpired: the leaser still tracks the token, but the
//     escalation pause already terminalized the row, so the sweep's UPDATE
//     matches zero rows while the token is tracked.
//
// In both cases the handler must report SUCCESS and commit the task outcome;
// surfacing either sentinel would roll the task-side escalation back and leave
// the human-facing decision uncommitted. The red for these cases comes from
// mutating sweepQueue to return the sentinels instead of swallowing them.
func TestDaemonWorker_TerminalSweepQueueSentinelSilence(t *testing.T) {
	cases := []struct {
		name string
		// inject prepares the leaser/store so the sweep observes the named
		// sentinel without changing the handler under test.
		inject func(t *testing.T, f *terminalLockFixture)
	}{
		{
			name: "ErrQueueLeaseNotFound",
			inject: func(t *testing.T, f *terminalLockFixture) {
				// Drop the in-memory tracking without racing the mutation guard:
				// DeclineLease forgets the token but also expires the row, so the
				// row is re-armed afterward. The guard then still sees an active
				// grant (it reads the row, not the cache), while sweepQueue sees
				// an untracked token and a row the escalation pause terminalizes.
				ref := f.capture().storageRef
				if err := f.b.ownerLeaser().DeclineLease(context.Background(), ref); err != nil {
					t.Fatalf("decline lease to drop token tracking: %v", err)
				}
				if _, err := f.store.DB().Exec(
					`UPDATE task_queue SET lease_expires_at=? WHERE id=?`,
					timefmt.Format(time.Now().UTC().Add(time.Hour)), ref.Token,
				); err != nil {
					t.Fatalf("re-arm lease row after decline: %v", err)
				}
			},
		},
		{
			name: "ErrQueueLeaseExpired",
			inject: func(t *testing.T, f *terminalLockFixture) {
				// No injection: the leaser tracks the row and the escalation pause
				// terminalizes it, which is exactly the expiring state.
				_ = f
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newTerminalLockFixture(t, newExecutionMutationAudit(), false)
			f.lock()
			tc.inject(t, f)

			if err := f.report(context.Background(), "escalate"); err != nil {
				t.Fatalf("sweepQueue did not treat %s as silence: %v", tc.name, err)
			}
			if got := f.task().Status; got != model.TaskStatusEscalated {
				t.Fatalf("task status = %q, want escalated: the terminal transaction did not commit", got)
			}
			assertEscalateCrashQueueStatus(t, f.store, f.taskID, "failed")
		})
	}
}
