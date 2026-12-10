package weftlocal

import (
	"context"
	"errors"
	"testing"

	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/service"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

func TestLazyStoreDispatchSessionCapability(t *testing.T) {
	root := t.TempDir()
	s := newLazyStore(initializeLazyStoreRoot(t, root), root, false)
	t.Cleanup(func() {
		if err := s.Close(); err != nil {
			t.Error(err)
		}
	})
	svc := service.NewWorkSessionService(s)
	p := model.BeginWorkSession{TaskID: "ad-hoc", AgentID: "enqueue", RepoRoot: root, ExecutionSource: "daemon.enqueue"}
	first, _, err := svc.BeginOrResume(context.Background(), p)
	if err != nil {
		t.Fatal(err)
	}
	p.AgentID = "worker"
	p.ExecutionSource = "daemon.worker"
	resumed, yes, err := svc.BeginOrResume(context.Background(), p)
	if err != nil || !yes || resumed.ID != first.ID {
		t.Fatalf("dispatch did not reach atomic session begin: resumed=%v err=%v", yes, err)
	}
	p.ExecutionSource = "daemon.redispatch"
	p.Metadata = map[string]string{"escalation_id": "next"}
	replacement, _, err := svc.BeginOrResume(context.Background(), p)
	if err != nil {
		t.Fatal(err)
	}
	old, err := s.GetWorkSession(context.Background(), first.ID)
	if err != nil {
		t.Fatal(err)
	}
	if old.Status != model.WorkSessionStatusAbandoned || replacement.ID == first.ID {
		t.Fatal("superseded session remains active")
	}
	if _, err := svc.End(context.Background(), replacement.ID, model.WorkSessionStatusEnded); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.End(context.Background(), replacement.ID, model.WorkSessionStatusEnded); err != nil {
		t.Fatal("repeated session end was refused")
	}
	if _, err := svc.End(context.Background(), replacement.ID, model.WorkSessionStatusCancelled); !errors.Is(err, model.ErrConflict) {
		t.Fatal("terminal history was rewritten")
	}
}

// racingSessionEnd commits the same real SQLite closure after the service read.
type racingSessionEnd struct{ storage.WorkSessionStore }

func (s racingSessionEnd) EndWorkSession(ctx context.Context, id string, p model.EndWorkSession) (*model.WorkSession, error) {
	if _, err := s.WorkSessionStore.EndWorkSession(ctx, id, p); err != nil {
		return nil, err
	}
	return s.WorkSessionStore.EndWorkSession(ctx, id, p)
}
func TestLazyStoreSessionEndRacingClosure(t *testing.T) {
	root := t.TempDir()
	s := newLazyStore(initializeLazyStoreRoot(t, root), root, false)
	t.Cleanup(func() {
		if err := s.Close(); err != nil {
			t.Error(err)
		}
	})
	ws, err := s.BeginWorkSession(context.Background(), model.BeginWorkSession{TaskID: "ad-hoc", AgentID: "operator", RepoRoot: root, ExecutionSource: "manual"})
	if err != nil {
		t.Fatal(err)
	}
	svc := service.NewWorkSessionService(racingSessionEnd{WorkSessionStore: s})
	if _, err := svc.End(context.Background(), ws.ID, model.WorkSessionStatusEnded); err != nil {
		t.Fatalf("racing same-status end was refused: %v", err)
	}
}
