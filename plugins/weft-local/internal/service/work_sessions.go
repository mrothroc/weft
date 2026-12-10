package service

import (
	"context"
	"errors"
	"fmt"

	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

// WorkSessionService centralizes work-session begin/resume idempotency.
type WorkSessionService struct {
	store storage.WorkSessionStore
}

// NewWorkSessionService constructs a WorkSessionService backed by the given
// store.
func NewWorkSessionService(store storage.WorkSessionStore) *WorkSessionService {
	if store == nil {
		panic("service.NewWorkSessionService: store must not be nil")
	}
	return &WorkSessionService{store: store}
}

// BeginOrResume uses atomic attempt semantics for managed task dispatches.
// Other sources retain agent-and-target resume semantics.
func (s *WorkSessionService) BeginOrResume(ctx context.Context, p model.BeginWorkSession) (*model.WorkSession, bool, error) {
	if p.TaskID != "" && model.IsManagedDispatchSource(p.ExecutionSource) {
		port, ok := s.store.(storage.DispatchWorkSessionStore)
		if !ok {
			return nil, false, &storage.UnsupportedCapabilityError{Capability: "dispatch_work_session"}
		}
		return port.BeginDispatchWorkSession(ctx, p)
	}
	filter := storage.WorkSessionFilter{
		AgentID: p.AgentID,
		Status:  model.WorkSessionStatusActive,
		Limit:   1,
	}
	if p.TaskID != "" {
		filter.TaskID = p.TaskID
	} else {
		filter.ReleaseID = p.ReleaseID
	}

	existing, err := s.store.ListWorkSessions(ctx, filter)
	if err != nil {
		return nil, false, fmt.Errorf("looking up active session: %w", err)
	}
	if len(existing) > 0 {
		full, err := s.store.GetWorkSession(ctx, existing[0].ID)
		if err != nil {
			return nil, false, fmt.Errorf("hydrating resumed session %s: %w", existing[0].ID, err)
		}
		return full, true, nil
	}

	created, err := s.store.BeginWorkSession(ctx, p)
	if err != nil {
		return nil, false, err
	}
	return created, false, nil
}

// End transitions an active session to a terminal status.
func (s *WorkSessionService) End(ctx context.Context, id string, status model.WorkSessionStatus) (*model.WorkSession, error) {
	p := model.EndWorkSession{Status: status}
	if err := storage.ValidateEndWorkSession(p); err != nil {
		return nil, err
	}
	current, err := s.store.GetWorkSession(ctx, id)
	if err != nil {
		return nil, err
	}
	if current.Status != model.WorkSessionStatusActive && current.Status == status {
		return current, nil
	}
	ended, err := s.store.EndWorkSession(ctx, id, p)
	if errors.Is(err, model.ErrConflict) {
		// A task finalizer can commit after the read above; retain its history.
		settled, readErr := s.store.GetWorkSession(ctx, id)
		if readErr != nil {
			return nil, readErr
		}
		if settled.Status == status {
			return settled, nil
		}
	}
	return ended, err
}
