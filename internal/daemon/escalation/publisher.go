// Package escalation manages human-in-the-loop escalation lifecycle for the
// daemon's autonomous agent orchestration. It persists pending escalations,
// resolves them when a human responds, and publishes resolution events so
// workers can resume execution.
package escalation

import "context"

// EscalationProvider abstracts read/resolve access to escalations so the MCP
// server can work with both local (SQLite Store) and cloud (C2/BFF) backends.
// Local mode uses *Store directly. Cloud mode uses a BFF-backed implementation
// that queries the C2 escalation API.
type EscalationProvider interface {
	ListPendingEscalations(ctx context.Context) ([]*Escalation, error)
	ResolveEscalation(ctx context.Context, id, answer, resolvedBy string) (*Escalation, error)
}

// PendingCountProvider exposes a cheap pending-escalation count without
// requiring callers to fetch full escalation records.
type PendingCountProvider interface {
	CountPendingEscalations(ctx context.Context) (int, error)
}

// ResolutionPublisher publishes escalation resolution events. The core repo
// defines this interface; cloud plugin implementations route the event to
// whatever resumption mechanism the provider uses.
type ResolutionPublisher interface {
	PublishResolution(ctx context.Context, event ResolutionEvent) error
}

// ResolutionEvent carries the data needed to resume a worker after escalation
// resolution. The event is intentionally minimal — consumers look up full
// execution context using the TaskID rather than embedding it here.
type ResolutionEvent struct {
	TaskID       string            `json:"task_id"`
	EscalationID string            `json:"escalation_id"`
	Answer       string            `json:"answer"`
	Question     string            `json:"question"`
	Metadata     map[string]string `json:"metadata,omitempty"`
}
