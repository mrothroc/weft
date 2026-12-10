// Package session provides in-memory session tracking for the weft daemon.
// Sessions represent active task executions and track progress over time.
package session

import (
	"log/slog"
	"sync"
	"time"
)

// Session represents an active task execution session.
//
// SessionID was added so the in-memory tracker can carry the persistent
// work-session id alongside its existing in-flight bookkeeping. Empty when
// no WorkSessionBeginner is wired at the daemon layer (e.g. test mode) — the
// tracker stays a pure in-memory primitive and never reaches into the
// persistent store itself.
type Session struct {
	AcquisitionID string
	TaskID        string
	ExecutorName  string
	SessionID     string // persistent work_sessions.id; empty when no beginner wired
	StartedAt     time.Time
	LastProgress  time.Time
	Percentage    int // 0-100 representing completion percentage
	Notes         string
}

// Tracker maintains a thread-safe registry of active sessions.
type Tracker struct {
	mu       sync.RWMutex
	sessions map[string]*Session // keyed by taskID
}

// NewTracker creates a new session tracker.
func NewTracker() *Tracker {
	return &Tracker{
		sessions: make(map[string]*Session),
	}
}

// StartSession begins tracking a new session for the given task.
// If a session already exists for this task, it is replaced (e.g. after timeout recovery).
//
// Callers that have no persistent work-session id should keep calling this
// entry point — it delegates to StartSessionWithID with an empty session id,
// preserving backward compatibility.
func (t *Tracker) StartSession(taskID, executorName string) {
	t.StartSessionWithID(taskID, executorName, "")
}

// StartSessionWithID records the persistent work-session id alongside the
// in-flight bookkeeping. Daemon dispatch loops call this after opening a row
// via WorkSessionBeginner.BeginWorkSession so the in-memory tracker and the
// persistent audit row stay paired.
func (t *Tracker) StartSessionWithID(taskID, executorName, sessionID string) {
	t.StartSessionWithAcquisition(taskID, executorName, sessionID, "")
}
func (t *Tracker) StartSessionWithAcquisition(taskID, executorName, sessionID, acquisition string) {
	now := time.Now()
	t.mu.Lock()
	defer t.mu.Unlock()
	if _, exists := t.sessions[taskID]; exists {
		slog.Warn("replacing existing session", "task_id", taskID, "executor", executorName)
	}
	t.sessions[taskID] = &Session{
		AcquisitionID: acquisition,
		TaskID:        taskID,
		ExecutorName:  executorName,
		SessionID:     sessionID,
		StartedAt:     now,
		LastProgress:  now,
	}
}

// UpdateProgress records a progress update for the given session.
// Returns false if no session exists for the task.
// Percentage is clamped to 0-100.
func (t *Tracker) UpdateProgress(taskID string, percentage int, notes string) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	s, ok := t.sessions[taskID]
	if !ok {
		return false
	}
	updateSessionProgress(s, percentage, notes)
	return true
}
func updateSessionProgress(s *Session, n int, notes string) {
	s.LastProgress = time.Now()
	s.Percentage = max(0, min(100, n))
	s.Notes = notes
}

func (t *Tracker) UpdateAcquisitionProgress(task, acquisition, session string, n int, notes string) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	s := t.sessions[task]
	if s == nil || s.AcquisitionID != acquisition || s.SessionID != session {
		return false
	}
	updateSessionProgress(s, n, notes)
	return true
}
func (t *Tracker) EndAcquisitionSession(task, acquisition, session string) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	s := t.sessions[task]
	if s == nil || s.AcquisitionID != acquisition || s.SessionID != session {
		return false
	}
	delete(t.sessions, task)
	return true
}

// EndSession removes the session for the given task.
// Returns false if no session exists.
func (t *Tracker) EndSession(taskID string) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	_, ok := t.sessions[taskID]
	if !ok {
		return false
	}
	delete(t.sessions, taskID)
	return true
}

// GetSession returns a copy of the session for the given task, or nil if none.
func (t *Tracker) GetSession(taskID string) *Session {
	t.mu.RLock()
	defer t.mu.RUnlock()
	s, ok := t.sessions[taskID]
	if !ok {
		return nil
	}
	// Return a copy to avoid data races.
	cp := *s
	return &cp
}

// ActiveSessions returns a snapshot of all active sessions.
func (t *Tracker) ActiveSessions() []*Session {
	t.mu.RLock()
	defer t.mu.RUnlock()
	result := make([]*Session, 0, len(t.sessions))
	for _, s := range t.sessions {
		cp := *s
		result = append(result, &cp)
	}
	return result
}

// StaleSessionsSince returns sessions whose LastProgress is before the given cutoff.
func (t *Tracker) StaleSessionsSince(cutoff time.Time) []*Session {
	t.mu.RLock()
	defer t.mu.RUnlock()
	var stale []*Session
	for _, s := range t.sessions {
		if s.LastProgress.Before(cutoff) {
			cp := *s
			stale = append(stale, &cp)
		}
	}
	return stale
}
