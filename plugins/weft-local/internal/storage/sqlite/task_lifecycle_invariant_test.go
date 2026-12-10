package sqlite

import (
	"errors"
	"testing"
	"time"

	"wefthq.dev/weft/plugins/weft-local/internal/model"
)

// TestValidateTaskLifecycleState_InProgressRequiresClaimedBy is the
// regression guard mirroring the stale empty-agent claim fix introduced
// in an earlier change.
//
// Without this invariant, a task could be written to status=in_progress with
// claimed_by="" (or whitespace) and become uncompletable through every
// legitimate path (claim -> already-claimed; complete -> wrong-owner;
// release -> wrong-owner). By rejecting the empty-claim in_progress state at
// the lifecycle boundary, the unrecoverable state can no longer be written.
//
// claimed_at is intentionally NOT required for in_progress: a lifecycle
// transition may retain the existing claim without re-stamping claimed_at.
func TestValidateTaskLifecycleState_InProgressRequiresClaimedBy(t *testing.T) {
	now := time.Now()

	tests := []struct {
		name        string
		status      model.TaskStatus
		claimedBy   string
		claimedAt   *time.Time
		completedAt *time.Time
		wantErr     bool
	}{
		// New in_progress invariant (the fix under test).
		{name: "in_progress empty claimed_by rejected", status: model.TaskStatusInProgress, claimedBy: "", claimedAt: nil, wantErr: true},
		{name: "in_progress whitespace claimed_by rejected", status: model.TaskStatusInProgress, claimedBy: "   ", claimedAt: nil, wantErr: true},
		{name: "in_progress non-empty claimed_by, nil claimed_at allowed", status: model.TaskStatusInProgress, claimedBy: "agent-1", claimedAt: nil, wantErr: false},
		{name: "in_progress non-empty claimed_by, with claimed_at allowed", status: model.TaskStatusInProgress, claimedBy: "agent-1", claimedAt: &now, wantErr: false},

		// Existing invariants preserved.
		{name: "claimed empty claimed_by rejected", status: model.TaskStatusClaimed, claimedBy: "", claimedAt: &now, wantErr: true},
		{name: "claimed nil claimed_at rejected", status: model.TaskStatusClaimed, claimedBy: "agent-1", claimedAt: nil, wantErr: true},
		{name: "claimed valid", status: model.TaskStatusClaimed, claimedBy: "agent-1", claimedAt: &now, wantErr: false},
		{name: "completed nil completed_at rejected", status: model.TaskStatusCompleted, claimedBy: "", claimedAt: nil, completedAt: nil, wantErr: true},
		{name: "completed with lingering claim rejected", status: model.TaskStatusCompleted, claimedBy: "agent-1", claimedAt: nil, completedAt: &now, wantErr: true},
		{name: "completed valid (claim cleared)", status: model.TaskStatusCompleted, claimedBy: "", claimedAt: nil, completedAt: &now, wantErr: false},

		// Unconstrained statuses.
		{name: "todo carries no claim constraint", status: model.TaskStatusTodo, claimedBy: "", claimedAt: nil, wantErr: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := validateTaskLifecycleState(tt.status, tt.claimedBy, tt.claimedAt, tt.completedAt)
			if tt.wantErr {
				if err == nil {
					t.Fatalf("validateTaskLifecycleState(%q, %q) = nil; want error", tt.status, tt.claimedBy)
				}
				if !errors.Is(err, model.ErrInvalid) {
					t.Fatalf("validateTaskLifecycleState(%q, %q) error = %v; want wrapped model.ErrInvalid", tt.status, tt.claimedBy, err)
				}
			} else if err != nil {
				t.Fatalf("validateTaskLifecycleState(%q, %q) = %v; want nil", tt.status, tt.claimedBy, err)
			}
		})
	}
}
