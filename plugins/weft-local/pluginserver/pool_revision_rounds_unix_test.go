//go:build unix

package pluginserver

import (
	"path/filepath"
	"testing"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/internal/daemon/escalation"
)

func TestRevisionRoundsPoolInbox(t *testing.T) {
	f := newCorePoolFixture(t)
	dispatched := f.Dispatch()
	worker, lease, ctx := f.acquire("pool-worker")
	poolFixtureOK(t, "lock grant", worker.LockTask(ctx, dispatched.TaskID, worker.Identity.WorkerID))
	poolFixtureOK(t, "ack grant", worker.AckTask(ctx, lease.LeaseToken))
	event := executor.EscalationEvent{
		TaskID: dispatched.TaskID, Reason: "STAGE_REVISION_ROUND_LIMIT",
		Question: "Artifact draft@r5, round 5. Address the open finding?",
		Metadata: map[string]string{"round_count": "5", "artifact_findings": `[{"message":"open finding","severity":"HIGH"}]`},
	}
	poolFixtureOK(t, "park pool task", worker.Escalate(ctx, lease.LeaseToken, event))
	inbox, err := escalation.NewStore(filepath.Join(f.root, ".weft", "daemon.db"))
	poolFixtureOK(t, "open pool inbox", err)
	defer func() { _ = inbox.Close() }()
	rows, err := inbox.ListAllEscalations(ctx)
	if err != nil || len(rows) != 1 || rows[0].Question != event.Question || rows[0].Metadata["artifact_findings"] != event.Metadata["artifact_findings"] {
		t.Fatalf("pool inbox lost escalation: %+v %v", rows, err)
	}
	snapshot := f.Inspect(dispatched.TaskID, lease.LeaseToken)
	if snapshot.TaskStatus != "escalated" || snapshot.ClaimHolder != "" || len(snapshot.PendingEscalationIDs) != 1 {
		t.Fatalf("pool did not park once: %+v", snapshot)
	}
}
