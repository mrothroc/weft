package weftlocal

import (
	"errors"
	"fmt"
	"testing"

	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
)

// TestMapError_SchemaVersionMismatch_IsIncompatibleDatabase verifies that a
// SchemaVersionMismatchError is surfaced with the dedicated
// INCOMPATIBLE_DATABASE protocol code (carrying its actionable "delete the
// local database to recreate" guidance) rather than being swallowed as a
// generic INTERNAL error — mirroring IncompatibleDatabaseError handling.
func TestMapError_SchemaVersionMismatch_IsIncompatibleDatabase(t *testing.T) {
	mismatch := &sqlite.SchemaVersionMismatchError{Have: 39, Want: sqlite.SchemaVersion}

	// Wrap it to prove errors.As unwrapping works, not just a top-level match.
	wrapped := fmt.Errorf("opening store: %w", mismatch)

	got := mapError(wrapped, "task")

	var pe *ProtocolError
	if !errors.As(got, &pe) {
		t.Fatalf("mapError returned %T, want *ProtocolError", got)
	}
	if pe.Code != "INCOMPATIBLE_DATABASE" {
		t.Fatalf("ProtocolError.Code = %q, want INCOMPATIBLE_DATABASE", pe.Code)
	}
	if pe.Message != mismatch.Error() {
		t.Fatalf("ProtocolError.Message = %q, want the SchemaVersionMismatchError message %q", pe.Message, mismatch.Error())
	}
}
