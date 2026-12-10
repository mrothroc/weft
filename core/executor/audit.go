package executor

import (
	"sync"
	"time"
)

// Action constants for AuditEvent entries.
const (
	ActionProvision        = "provision"
	ActionExecute          = "execute"
	ActionGate             = "gate"
	ActionCleanup          = "cleanup"
	ActionCredentialInject = "credential_inject"
)

// AuditEvent records a single lifecycle event.
type AuditEvent struct {
	Timestamp time.Time
	WorkerID  string
	TaskID    string
	Action    string // one of the Action* constants
	Details   string
}

// AuditTrail collects lifecycle events for audit and debugging.
// It is safe for concurrent use.
type AuditTrail struct {
	mu       sync.Mutex
	Events   []AuditEvent
	byTask   map[string][]int // taskID → indices into Events
	byWorker map[string][]int // workerID → indices into Events
}

// NewAuditTrail returns an empty AuditTrail.
func NewAuditTrail() *AuditTrail {
	return &AuditTrail{
		byTask:   make(map[string][]int),
		byWorker: make(map[string][]int),
	}
}

// Record appends an event to the trail.
func (a *AuditTrail) Record(workerID, taskID, action, details string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	idx := len(a.Events)
	a.Events = append(a.Events, AuditEvent{
		Timestamp: time.Now(),
		WorkerID:  workerID,
		TaskID:    taskID,
		Action:    action,
		Details:   details,
	})
	if taskID != "" {
		a.byTask[taskID] = append(a.byTask[taskID], idx)
	}
	if workerID != "" {
		a.byWorker[workerID] = append(a.byWorker[workerID], idx)
	}
}

// ForTask returns all events matching the given task ID.
// Returns copies to prevent callers from mutating the audit trail.
func (a *AuditTrail) ForTask(taskID string) []AuditEvent {
	a.mu.Lock()
	defer a.mu.Unlock()
	indices := a.byTask[taskID]
	out := make([]AuditEvent, len(indices))
	for i, idx := range indices {
		out[i] = a.Events[idx]
	}
	return out
}

// ForWorker returns all events matching the given worker ID.
func (a *AuditTrail) ForWorker(workerID string) []AuditEvent {
	a.mu.Lock()
	defer a.mu.Unlock()
	indices := a.byWorker[workerID]
	out := make([]AuditEvent, len(indices))
	for i, idx := range indices {
		out[i] = a.Events[idx]
	}
	return out
}
