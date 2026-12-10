package service

import (
	"context"
	"errors"
	"log/slog"
	"testing"

	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	shared "wefthq.dev/weft/plugins/weft-local/sharedhandlers/tasks"
)

type failingStatusAudit struct {
	storage.StatusLogStore
	err error
}

func (s failingStatusAudit) CreateStatusTransition(context.Context, model.CreateStatusTransition) (*model.StatusTransition, error) {
	return nil, s.err
}

type failingWorkAudit struct {
	storage.WorkLogStore
	err error
}

func (s failingWorkAudit) CreateWorkLog(context.Context, model.CreateWorkLog) (*model.WorkLog, error) {
	return nil, s.err
}

func TestCompletionAuditPropagatesInnerStoreFailure(t *testing.T) {
	failed := errors.New("injected audit write failure")
	for _, tc := range []struct {
		name  string
		ports AuditPorts
		want  error
	}{
		{"absent", AuditPorts{}, shared.ErrCapabilityUnavailable},
		{"errored", AuditPorts{StatusLog: failingStatusAudit{err: failed}, WorkLog: failingWorkAudit{err: failed}}, failed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sink := completionAudit{auditor: taskAuditor{ports: tc.ports, logger: slog.Default()}}
			for name, err := range map[string]error{
				"status": sink.RecordStatus(context.Background(), "task", shared.StatusClaimed, shared.StatusCompleted, "actor", "summary"),
				"work":   sink.RecordWork(context.Background(), "task", "actor", "complete", "summary"),
			} {
				if !errors.Is(err, tc.want) {
					t.Errorf("%s returned %v, want %v", name, err, tc.want)
				}
			}
		})
	}
}
