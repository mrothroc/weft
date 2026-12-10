package tasks

import (
	"context"
	"errors"
	"strings"
	"testing"
)

type unauditedStore struct{ TaskStore }

type unconfirmedStore struct{ *fakeStore }

func (s unconfirmedStore) UpdateLifecycleWithAudit(context.Context, string, LifecyclePatch) (*Task, error) {
	return &Task{Status: StatusCompleted}, nil
}

func TestLifecycleAuditRequiresCapabilityAndReceipt(t *testing.T) {
	for _, unconfirmed := range []bool{false, true} {
		name := "unsupported_before_mutation"
		if unconfirmed {
			name = "missing_confirmation"
		}
		t.Run(name, func(t *testing.T) {
			s := newFakeStore()
			original := seedTodo(s, "audit-task")
			original.Status, original.ClaimedBy = StatusClaimed, "actor"
			s.seed(original)
			var store TaskStore = unauditedStore{s}
			if unconfirmed {
				store = unconfirmedStore{s}
			}
			h := buildHandler(store, nullAuthorizer{}, nil)
			got, err := h.Complete(context.Background(), original.ID, "nonempty", Actor{AgentID: "actor"})
			if got != nil || err == nil {
				t.Fatalf("missing audit capability/confirmation acknowledged: %v %v", got, err)
			}
			if !unconfirmed && !errors.Is(err, ErrCapabilityUnavailable) {
				t.Fatalf("unsupported error = %v", err)
			}
			row, _ := s.GetTask(context.Background(), original.ID)
			if row.Status != original.Status || !row.UpdatedAt.Equal(original.UpdatedAt) || len(s.history) != 0 {
				t.Fatalf("unsupported writer mutated task: %+v", row)
			}
		})
	}
}

type workErrorAudit struct{ err error }

func (a workErrorAudit) RecordStatus(context.Context, string, Status, Status, string, string) error {
	return errors.New("separate status write must not be called")
}
func (a workErrorAudit) RecordWork(context.Context, string, string, string, string) error {
	return a.err
}

func TestLifecycleAuditWorkAbsenceVersusError(t *testing.T) {
	writeErr := errors.New("injected work failure")
	for _, tc := range []struct {
		name    string
		audit   AuditSink
		wantErr bool
	}{
		{"no_supplemental_sink", nil, false},
		{"absent_by_design", workErrorAudit{ErrCapabilityUnavailable}, false},
		{"write_failed", workErrorAudit{writeErr}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newFakeStore()
			row := seedTodo(s, "work-task")
			row.Status, row.ClaimedBy = StatusClaimed, "actor"
			s.seed(row)
			h := buildHandler(s, nullAuthorizer{}, tc.audit)
			got, err := h.Complete(context.Background(), row.ID, "summary remains durable", Actor{AgentID: "actor"})
			if tc.wantErr {
				if got != nil || !errors.Is(err, writeErr) || !strings.Contains(err.Error(), "status history committed") {
					t.Fatalf("work error not surfaced with commit scope: %v %v", got, err)
				}
			} else if err != nil || got == nil {
				t.Fatalf("legitimately absent work capability refused: %v", err)
			}
			if len(s.history) != 1 || *s.history[0].ChangeReason != "summary remains durable" {
				t.Fatal("required status history absent")
			}
		})
	}
}
