package service

import (
	"context"
	"errors"
	"testing"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

// seedRedispatchReservation puts a task into the exact state `daemon redispatch`
// leaves it in: in_progress, claimed by the shared synthetic sentinel, no lock.
func seedRedispatchReservation(t *testing.T, svc *TaskService, taskID, claimant string) {
	t.Helper()
	if _, err := svc.TransitionTask(context.Background(), taskID, TaskTransitionCommand{Status: model.TaskStatusInProgress, Reason: "daemon redispatch with model gpt-5", Force: true, ClaimedBy: claimant}); err != nil {
		t.Fatalf("seed redispatch reservation: %v", err)
	}
}

// TestAdoptRedispatchClaim_TransfersOwnership is the contract this method
// exists for: the leasing worker becomes the owner, so the ownership-gated
// writes of the resumed run — the gate-evaluation audit above all — land.
func TestAdoptRedispatchClaim_TransfersOwnership(t *testing.T) {
	ctx := context.Background()
	svc, store := newPluginTestTaskService(t)
	project := createProjectForPluginTasks(t, store)
	task, err := svc.Create(ctx, model.CreateTask{ProjectID: project, Title: "resumed"})
	if err != nil {
		t.Fatal(err)
	}
	seedRedispatchReservation(t, svc, task.ID, daemonproto.RedispatchClaimant)

	adopted, err := svc.AdoptRedispatchClaim(ctx, task.ID, "worker-abc", "adopted redispatch claim for leased task")
	if err != nil {
		t.Fatalf("adopt: %v", err)
	}
	if !adopted {
		t.Fatal("expected adoption to report true")
	}

	after, err := store.GetTask(ctx, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	if after.ClaimedBy != "worker-abc" || after.AssignedTo != "worker-abc" {
		t.Fatalf("after adopt: claimed_by=%q assigned_to=%q, want worker-abc", after.ClaimedBy, after.AssignedTo)
	}
	if after.Status != model.TaskStatusInProgress {
		t.Fatalf("adopt changed status to %q, want in_progress unchanged", after.Status)
	}

	// The handoff is AUDITABLE, not a silent re-claim (ADR 0001 decision 4).
	logs, err := store.ListWorkLogs(ctx, storage.WorkLogFilter{TaskID: task.ID})
	if err != nil {
		t.Fatal(err)
	}
	var found bool
	for _, entry := range logs {
		if entry.EventType == model.WorkLogEventClaim && entry.AgentName == "worker-abc" {
			found = true
		}
	}
	if !found {
		t.Fatalf("no claim work-log event by the adopter: %+v", logs)
	}

	// The guard is the audit's integrity and is UNTOUCHED: after adoption the
	// true owner records, and a different agent is still refused.
	rec := executor.GateEvaluationRecord{TaskID: task.ID, GateName: "verification", SchemaVersion: 1,
		EvaluationID: "evaluation-1", Outcome: "rejected"}
	if err := svc.RecordGateEvaluation(ctx, task.ID, "worker-abc", rec); err != nil {
		t.Fatalf("owner refused after adoption: %v", err)
	}
	if err := svc.RecordGateEvaluation(ctx, task.ID, "someone-else", rec); !errors.Is(err, model.ErrForbidden) {
		t.Fatalf("non-owner not refused after adoption: err=%v", err)
	}
}

// TestAdoptRedispatchClaim_OnlyTouchesTheSentinel pins the deliberately narrow
// no-op contract: adoption never claims an unclaimed task (a FIRST run
// establishes ownership through the ordinary claim path) and never displaces a
// real owner.
func TestAdoptRedispatchClaim_OnlyTouchesTheSentinel(t *testing.T) {
	ctx := context.Background()
	svc, store := newPluginTestTaskService(t)
	project := createProjectForPluginTasks(t, store)

	t.Run("unclaimed task is left alone", func(t *testing.T) {
		task, err := svc.Create(ctx, model.CreateTask{ProjectID: project, Title: "first run"})
		if err != nil {
			t.Fatal(err)
		}
		adopted, err := svc.AdoptRedispatchClaim(ctx, task.ID, "worker-abc", "reason")
		if err != nil || adopted {
			t.Fatalf("adopt unclaimed = (%v, %v), want (false, nil)", adopted, err)
		}
		after, err := store.GetTask(ctx, task.ID)
		if err != nil {
			t.Fatal(err)
		}
		if after.ClaimedBy != "" || after.Status != model.TaskStatusTodo {
			t.Fatalf("unclaimed task mutated: claimed_by=%q status=%q", after.ClaimedBy, after.Status)
		}
	})

	t.Run("foreign owner is never displaced", func(t *testing.T) {
		task, err := svc.Create(ctx, model.CreateTask{ProjectID: project, Title: "foreign"})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := svc.Claim(ctx, task.ID, "agent-someone-else"); err != nil {
			t.Fatal(err)
		}
		adopted, err := svc.AdoptRedispatchClaim(ctx, task.ID, "worker-abc", "reason")
		if err != nil || adopted {
			t.Fatalf("adopt foreign = (%v, %v), want (false, nil)", adopted, err)
		}
		after, err := store.GetTask(ctx, task.ID)
		if err != nil {
			t.Fatal(err)
		}
		if after.ClaimedBy != "agent-someone-else" {
			t.Fatalf("foreign owner displaced: claimed_by=%q", after.ClaimedBy)
		}
	})

	t.Run("adoption is idempotent", func(t *testing.T) {
		task, err := svc.Create(ctx, model.CreateTask{ProjectID: project, Title: "idempotent"})
		if err != nil {
			t.Fatal(err)
		}
		seedRedispatchReservation(t, svc, task.ID, daemonproto.RedispatchClaimant)
		if adopted, err := svc.AdoptRedispatchClaim(ctx, task.ID, "worker-abc", "reason"); err != nil || !adopted {
			t.Fatalf("first adopt = (%v, %v)", adopted, err)
		}
		if adopted, err := svc.AdoptRedispatchClaim(ctx, task.ID, "worker-abc", "reason"); err != nil || adopted {
			t.Fatalf("second adopt = (%v, %v), want (false, nil)", adopted, err)
		}
	})

	t.Run("empty agent is rejected", func(t *testing.T) {
		task, err := svc.Create(ctx, model.CreateTask{ProjectID: project, Title: "empty agent"})
		if err != nil {
			t.Fatal(err)
		}
		seedRedispatchReservation(t, svc, task.ID, daemonproto.RedispatchClaimant)
		if _, err := svc.AdoptRedispatchClaim(ctx, task.ID, "   ", "reason"); !errors.Is(err, model.ErrInvalid) {
			t.Fatalf("empty agent err = %v, want ErrInvalid", err)
		}
	})

	t.Run("the reservation is refused as an adopter", func(t *testing.T) {
		task, err := svc.Create(ctx, model.CreateTask{ProjectID: project, Title: "sentinel adopter"})
		if err != nil {
			t.Fatal(err)
		}
		seedRedispatchReservation(t, svc, task.ID, daemonproto.RedispatchClaimant)
		// The sentinel is a reservation, not an owner: adopting into it would write
		// a claim work-log event attributed to a non-owner, so it is refused loudly
		// rather than reported as a silent no-op.
		if _, err := svc.AdoptRedispatchClaim(ctx, task.ID, daemonproto.RedispatchClaimant, "reason"); !errors.Is(err, model.ErrInvalid) {
			t.Fatalf("sentinel adopter err = %v, want ErrInvalid", err)
		}
		after, err := store.GetTask(ctx, task.ID)
		if err != nil {
			t.Fatal(err)
		}
		if after.ClaimedBy != daemonproto.RedispatchClaimant {
			t.Fatalf("sentinel adopter mutated the claim: claimed_by=%q", after.ClaimedBy)
		}
	})

	t.Run("missing task row is a no-op", func(t *testing.T) {
		adopted, err := svc.AdoptRedispatchClaim(ctx, "does-not-exist", "worker-abc", "reason")
		if err != nil || adopted {
			t.Fatalf("adopt missing = (%v, %v), want (false, nil) — a task_queue row may exist with no tasks row", adopted, err)
		}
	})
}
