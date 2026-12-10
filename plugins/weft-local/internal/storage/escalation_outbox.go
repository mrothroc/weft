package storage

import (
	"context"
	"encoding/json"
	"time"
)

const EscalationPauseIDKey = "weft_local_pause_id"

// PendingEscalation is the local producer's immutable delivery intent. Answers
// and resolution remain owned by the daemon escalation store.
type PendingEscalation struct {
	PauseID        string
	TaskID         string
	ProjectRoot    string
	PayloadVersion int
	EventJSON      json.RawMessage
	CreatedAt      time.Time
}

// EscalationOutboxStore serializes delivery across processes sharing the store.
// Callers prepare external resources BEFORE DeliverPendingEscalation. Its
// callback runs under a write transaction and must never re-enter this store.
type EscalationOutboxStore interface {
	ListPendingEscalations(ctx context.Context, afterPauseID string, limit int) ([]PendingEscalation, error)
	DeliverPendingEscalation(ctx context.Context, pauseID string, deliver func(PendingEscalation) error) error
}
