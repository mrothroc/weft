package pluginserver

import (
	"errors"
	"fmt"
	"testing"

	"wefthq.dev/weft/core/plugin/transport"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
)

// TestMapLockStoreError_ConflictSurfacesAsConflict pins the lock-handler error
// contract: a stale optimistic-concurrency token from the LockedBy UpdateTask
// write surfaces as model.ErrConflict and must map to the CONFLICT wire code
// (a concurrent writer raced the lock/unlock), not the generic INTERNAL code.
func TestMapLockStoreError_ConflictSurfacesAsConflict(t *testing.T) {
	t.Parallel()
	// A wrapped ErrConflict (mirrors how storage returns a stale OCC token).
	err := mapLockStoreError(fmt.Errorf("update task t-1 stale token: %w", model.ErrConflict))

	var pe *transport.ProtocolError
	if !errors.As(err, &pe) {
		t.Fatalf("mapLockStoreError returned %T, want *transport.ProtocolError", err)
	}
	if pe.Code != "CONFLICT" {
		t.Fatalf("OCC conflict mapped to %q, want CONFLICT", pe.Code)
	}
}

// TestMapLockStoreError_NonConflictStaysInternal verifies an unrelated store
// error keeps the INTERNAL mapping (only OCC conflicts are reclassified).
func TestMapLockStoreError_NonConflictStaysInternal(t *testing.T) {
	t.Parallel()
	err := mapLockStoreError(errors.New("disk write failed"))

	var pe *transport.ProtocolError
	if !errors.As(err, &pe) {
		t.Fatalf("mapLockStoreError returned %T, want *transport.ProtocolError", err)
	}
	if pe.Code != "INTERNAL" {
		t.Fatalf("non-conflict error mapped to %q, want INTERNAL", pe.Code)
	}
}
