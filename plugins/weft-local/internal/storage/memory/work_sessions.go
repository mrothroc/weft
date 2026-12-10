package memory

import (
	"context"
	"fmt"
	"sync"
	"time"

	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

// maxWorkSessions caps the in-memory ring buffer. Beyond this point, the
// oldest session is evicted FIFO. Matches the maxJournalEntries precedent.
const maxWorkSessions = 1000

// WorkSessionStore is a volatile, in-process work-session store for use in
// cloud mode when no persistent backend is wired (or in tests that need a
// dependency-free WorkSessionStore). Eviction is FIFO at maxWorkSessions.
//
// This store does NOT model optimistic concurrency: the API is the same
// shape as the SQLite store but `ErrConflict` is only returned for the
// "session not active" guard, not for stale snapshots. Single-process
// callers cannot race themselves in a way that matters here.
type WorkSessionStore struct {
	mu       sync.Mutex
	sessions []model.WorkSession // ordered oldest-first for FIFO eviction
	nextID   int
	// now supplies the current time for session timestamps.
	// Production wires time.Now (via NewWorkSessionStore); tests inject a
	// deterministic clock with WithClock so timing-sensitive provenance
	// assertions don't depend on wall-clock sleeps.
	now func() time.Time
}

// WorkSessionStoreOption configures a WorkSessionStore at construction.
type WorkSessionStoreOption func(*WorkSessionStore)

// WithClock overrides the store's time source. It is intended primarily for
// tests that need deterministic timestamps. The supplied function
// must be safe for concurrent use. A nil clock is ignored (the default
// time.Now is retained).
func WithClock(clock func() time.Time) WorkSessionStoreOption {
	return func(s *WorkSessionStore) {
		if clock != nil {
			s.now = clock
		}
	}
}

// NewWorkSessionStore returns a ready-to-use in-memory work-session store.
// By default it reads the current time from time.Now; pass WithClock to
// inject a deterministic clock.
func NewWorkSessionStore(opts ...WorkSessionStoreOption) *WorkSessionStore {
	s := &WorkSessionStore{now: time.Now}
	for _, opt := range opts {
		opt(s)
	}
	return s
}

// memID generates a deterministic, monotonically-increasing id with a "mem-"
// prefix to distinguish from SQLite-generated hex IDs.
func (s *WorkSessionStore) memID(kind string) string {
	s.nextID++
	return fmt.Sprintf("mem-%s-%d", kind, s.nextID)
}

func (s *WorkSessionStore) findIndexLocked(id string) int {
	for i := range s.sessions {
		if s.sessions[i].ID == id {
			return i
		}
	}
	return -1
}

// BeginWorkSession inserts a new active session and returns a copy.
func (s *WorkSessionStore) BeginWorkSession(_ context.Context, p model.BeginWorkSession) (*model.WorkSession, error) {
	if err := storage.ValidateBeginWorkSession(p); err != nil {
		return nil, err
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	now := s.now().UTC()
	ws := model.WorkSession{
		ID:              s.memID("ws"),
		AgentID:         p.AgentID,
		TaskID:          p.TaskID,
		ReleaseID:       p.ReleaseID,
		RepoRoot:        p.RepoRoot,
		BaselineGitSHA:  p.BaselineGitSHA,
		DirtyTreeHash:   p.DirtyTreeHash,
		ExecutionSource: p.ExecutionSource,
		Status:          model.WorkSessionStatusActive,
		StartedAt:       now,
		CreatedAt:       now,
		UpdatedAt:       now,
	}
	if p.Metadata != nil {
		ws.Metadata = make(map[string]string, len(p.Metadata))
		for k, v := range p.Metadata {
			ws.Metadata[k] = v
		}
	}

	s.sessions = append(s.sessions, ws)
	if len(s.sessions) > maxWorkSessions {
		s.sessions = s.sessions[len(s.sessions)-maxWorkSessions:]
	}

	copy := cloneWorkSession(ws)
	return &copy, nil
}

// EndWorkSession transitions a session to a terminal status. Returns
// ErrConflict if the session is not currently active, ErrNotFound if no such
// id exists, ErrInvalid for unsupported terminal status values.
func (s *WorkSessionStore) EndWorkSession(_ context.Context, id string, p model.EndWorkSession) (*model.WorkSession, error) {
	if err := storage.ValidateEndWorkSession(p); err != nil {
		return nil, err
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	idx := s.findIndexLocked(id)
	if idx < 0 {
		return nil, fmt.Errorf("work session %s: %w", id, model.ErrNotFound)
	}
	if s.sessions[idx].Status != model.WorkSessionStatusActive {
		return nil, fmt.Errorf("work session %s already in terminal status %q: %w", id, s.sessions[idx].Status, model.ErrConflict)
	}

	now := s.now().UTC()
	s.sessions[idx].Status = p.Status
	s.sessions[idx].EndedAt = &now
	s.sessions[idx].UpdatedAt = now
	if len(p.Metadata) > 0 {
		if s.sessions[idx].Metadata == nil {
			s.sessions[idx].Metadata = make(map[string]string)
		}
		for key, value := range p.Metadata {
			s.sessions[idx].Metadata[key] = value
		}
	}

	copy := cloneWorkSession(s.sessions[idx])
	return &copy, nil
}

// GetWorkSession returns a deep copy of the session.
func (s *WorkSessionStore) GetWorkSession(_ context.Context, id string) (*model.WorkSession, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	idx := s.findIndexLocked(id)
	if idx < 0 {
		return nil, fmt.Errorf("work session %s: %w", id, model.ErrNotFound)
	}
	out := cloneWorkSession(s.sessions[idx])
	return &out, nil
}

// ListWorkSessions returns matching sessions, newest first.
func (s *WorkSessionStore) ListWorkSessions(_ context.Context, filter storage.WorkSessionFilter) ([]model.WorkSession, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	matched := []model.WorkSession{}
	// Iterate newest-first.
	for i := len(s.sessions) - 1; i >= 0; i-- {
		ws := s.sessions[i]
		if filter.AgentID != "" && ws.AgentID != filter.AgentID {
			continue
		}
		if filter.TaskID != "" && ws.TaskID != filter.TaskID {
			continue
		}
		if filter.ReleaseID != "" && ws.ReleaseID != filter.ReleaseID {
			continue
		}
		if filter.RepoRoot != "" && ws.RepoRoot != filter.RepoRoot {
			continue
		}
		if filter.Status != "" && ws.Status != filter.Status {
			continue
		}
		matched = append(matched, cloneWorkSession(ws))
	}

	if filter.Offset > 0 {
		if filter.Offset >= len(matched) {
			return []model.WorkSession{}, nil
		}
		matched = matched[filter.Offset:]
	}
	if filter.Limit > 0 && filter.Limit < len(matched) {
		matched = matched[:filter.Limit]
	}
	return matched, nil
}

// cloneWorkSession returns a deep copy so callers can mutate without
// touching the store's internal state.
func cloneWorkSession(ws model.WorkSession) model.WorkSession {
	out := ws
	if ws.EndedAt != nil {
		t := *ws.EndedAt
		out.EndedAt = &t
	}
	if ws.Metadata != nil {
		out.Metadata = make(map[string]string, len(ws.Metadata))
		for k, v := range ws.Metadata {
			out.Metadata[k] = v
		}
	}
	return out
}

// MergeWorkSessionMetadata binds an active execution without a terminal change.
func (s *WorkSessionStore) MergeWorkSessionMetadata(_ context.Context, id string, metadata map[string]string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	idx := s.findIndexLocked(id)
	if idx < 0 {
		return fmt.Errorf("work session %s: %w", id, model.ErrNotFound)
	}
	if s.sessions[idx].Status != model.WorkSessionStatusActive {
		return model.ErrConflict
	}
	if s.sessions[idx].Metadata == nil {
		s.sessions[idx].Metadata = make(map[string]string)
	}
	for key, value := range metadata {
		s.sessions[idx].Metadata[key] = value
	}
	s.sessions[idx].UpdatedAt = s.now().UTC()
	return nil
}
