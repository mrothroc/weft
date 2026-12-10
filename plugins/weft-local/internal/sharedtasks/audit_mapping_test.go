package sharedtasks

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"

	shared "wefthq.dev/weft/plugins/weft-local/sharedhandlers/tasks"
	"wefthq.dev/weft/plugins/weft-local/storage"
)

func TestLifecycleAuditMappingRoundTrip(t *testing.T) {
	now := time.Date(2026, 9, 25, 12, 30, 0, 123456789, time.UTC)
	status, owner, reason, empty := shared.StatusCompleted, "actor", "nonempty summary", ""
	receipt := false
	for _, tc := range []struct {
		name  string
		patch shared.LifecyclePatch
	}{
		{"absent", shared.LifecyclePatch{}},
		{"clear", shared.LifecyclePatch{ClaimedBy: &empty, AssignedTo: &empty, ClaimedAt: shared.TimePatch{Set: true}, CompletedAt: shared.TimePatch{Set: true}, ChangeReason: &empty}},
		{"populated", shared.LifecyclePatch{Status: &status, ClaimedBy: &owner, AssignedTo: &owner, ClaimedAt: shared.TimePatch{Set: true, Value: &now}, CompletedAt: shared.TimePatch{Set: true, Value: &now}, ExpectedUpdatedAt: &now, WriteStatusHistory: true, ChangedBy: owner, ChangeReason: &reason, StatusHistoryRecorded: &receipt}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			local := patchToLocal(tc.patch)
			// Decode through the actual persistence interfaces, not private fields.
			var persisted storage.AuditedTaskLifecycleUpdate = local
			a := persisted.LifecycleAudit()
			back := shared.LifecyclePatch{ClaimedBy: persisted.ClaimedBy(), AssignedTo: persisted.AssignedTo(), ExpectedUpdatedAt: persisted.ExpectedUpdatedAt(), WriteStatusHistory: a.WriteStatusHistory, ChangedBy: a.ChangedBy, ChangeReason: a.ChangeReason, StatusHistoryRecorded: a.StatusHistoryRecorded}
			if v := persisted.Status(); v != nil {
				s := shared.Status(*v)
				back.Status = &s
			}
			if v := persisted.ClaimedAt(); v != nil {
				back.ClaimedAt = shared.TimePatch{Set: true, Value: *v}
			}
			if v := persisted.CompletedAt(); v != nil {
				back.CompletedAt = shared.TimePatch{Set: true, Value: *v}
			}
			if !reflect.DeepEqual(back, tc.patch) || back.StatusHistoryRecorded != tc.patch.StatusHistoryRecorded {
				t.Fatalf("lossy roundtrip: got=%+v want=%+v", back, tc.patch)
			}
		})
	}
}

func TestLocalAuditAbsentInnerStores(t *testing.T) {
	a := localAudit{}
	for name, err := range map[string]error{
		"status": a.RecordStatus(context.Background(), "task", shared.StatusClaimed, shared.StatusCompleted, "actor", "reason"),
		"work":   a.RecordWork(context.Background(), "task", "actor", "complete", "reason"),
	} {
		if !errors.Is(err, shared.ErrCapabilityUnavailable) {
			t.Errorf("%s absent store returned %v", name, err)
		}
	}
}

type unreachableWorkLog struct{ storage.WorkLogStore }

func TestLocalAuditUnsupportedEscalationEvent(t *testing.T) {
	// The nonnil store has no callable writer. The event must be classified
	// before invoking it, rather than converting an arbitrary SQL error.
	a := localAudit{workLog: unreachableWorkLog{}}
	err := a.RecordWork(context.Background(), "task", "actor", "escalation_resolved", "answer")
	if !errors.Is(err, shared.ErrCapabilityUnavailable) {
		t.Fatalf("unsupported escalation event = %v", err)
	}
}
