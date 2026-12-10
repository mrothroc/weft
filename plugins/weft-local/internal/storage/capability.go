package storage

import (
	"context"
	"fmt"

	"wefthq.dev/weft/plugins/weft-local/internal/model"
)

// WorkSessionMetadataMerger is optional; absence refuses execution binding.
// It is separate from Store so existing implementations remain source compatible.
type WorkSessionMetadataMerger interface {
	MergeWorkSessionMetadata(context.Context, string, map[string]string) error
}

// UnsupportedCapabilityError identifies a required optional storage operation.
type UnsupportedCapabilityError struct{ Capability string }

func (e *UnsupportedCapabilityError) Error() string {
	return fmt.Sprintf("store does not support %s", e.Capability)
}
func (e *UnsupportedCapabilityError) UnsupportedCapability() string { return e.Capability }

// DispatchWorkSessionStore atomically begins or replaces a managed attempt.
// It is optional so other session backends keep their existing contract.
type DispatchWorkSessionStore interface {
	BeginDispatchWorkSession(context.Context, model.BeginWorkSession) (*model.WorkSession, bool, error)
}
