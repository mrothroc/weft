package adhoclease

import (
	"context"
	"errors"

	"wefthq.dev/weft/core/executor"
)

// Stable codes for WorkspaceDiscardRefusal. They name the rule that refused a
// recovery-discard and never carry storage text or identity beyond the
// workspace the operator already named.
const (
	// WorkspaceDiscardUseReclaim marks a retained workspace whose artifact
	// recovery makes it reclaimable instead of discardable.
	WorkspaceDiscardUseReclaim = "discard_use_reclaim"
	// WorkspaceDiscardCompletedRun marks a retained workspace whose run
	// reported completion; no supported command removes it.
	WorkspaceDiscardCompletedRun = "discard_completed_run"
	// WorkspaceDiscardDrainUnproven marks a binding-recovered drain that also
	// has a terminal report, a combination discard cannot accept.
	WorkspaceDiscardDrainUnproven = "discard_drain_unproven"
	// WorkspaceDiscardDispositionUnsupported marks any other recorded
	// disposition the discard preflight rejects.
	WorkspaceDiscardDispositionUnsupported = "discard_disposition_unsupported"
	// WorkspaceDiscardUnsettledIneligible marks a recovery-unsettled workspace
	// that lacks a qualifying recovery receipt or proof of an empty failed checkout.
	WorkspaceDiscardUnsettledIneligible = "discard_unsettled_ineligible"
	// WorkspaceRemovalUnresolved marks a workspace whose earlier removal
	// operation never finished; nothing resumes it yet.
	WorkspaceRemovalUnresolved = "removal_unresolved"
)

// WorkspaceDiscardRefusal is the typed refusal for recovery-discard. It names
// the refusing rule, states one plain sentence, and carries the supported next
// command when one exists. It always unwraps to ErrConflict, so every existing
// errors.Is(err, ErrConflict) caller keeps working.
type WorkspaceDiscardRefusal struct {
	Code   string   `json:"code"`
	Reason string   `json:"reason"`
	Next   []string `json:"next,omitempty"`
}

// Error reports the stable code and the plain reason only; it carries no
// storage text.
func (e *WorkspaceDiscardRefusal) Error() string {
	return e.Code + ": " + e.Reason
}

// Is keeps the refusal inside the existing ErrConflict contract.
func (e *WorkspaceDiscardRefusal) Is(target error) bool { return target == ErrConflict }

// Unwrap keeps errors.Is and errors.As walking to ErrConflict as well.
func (e *WorkspaceDiscardRefusal) Unwrap() error { return ErrConflict }

// discardRefusal builds one typed refusal plus the exact supported next command
// argv for the code. The argv is raw: callers quote it for their surface.
func (s *Store) discardRefusal(code string, g Grant, r executor.WorktreeRecord) *WorkspaceDiscardRefusal {
	return &WorkspaceDiscardRefusal{
		Code:   code,
		Reason: workspaceDiscardRefusalReason(code),
		Next:   workspaceDiscardNextCommand(code, g.SourceRoot, r),
	}
}

func workspaceDiscardRefusalReason(code string) string {
	switch code {
	case WorkspaceDiscardUseReclaim:
		return "this workspace retains an artifact recovery and must be reclaimed with recovery-reclaim instead of discarded"
	case WorkspaceDiscardCompletedRun:
		return "the run reported completion, and neither recovery-reclaim nor recovery-discard removes a completed run's retained workspace"
	case WorkspaceDiscardDrainUnproven:
		return "the run's process drain was recovered by a binding recovery, but a terminal report is recorded, and discard cannot accept that combination"
	case WorkspaceDiscardDispositionUnsupported:
		return "this workspace's recorded disposition does not permit discard"
	case WorkspaceDiscardUnsettledIneligible:
		return "this recovery-unsettled workspace lacks a qualifying recovery receipt or proof of an empty failed checkout"
	case WorkspaceRemovalUnresolved:
		return "an earlier removal of this workspace started and did not finish, and no supported command resumes it yet"
	default:
		return "this workspace cannot be discarded"
	}
}

// workspaceDiscardNextCommand returns the supported next command for a code, or
// nil when no supported command removes the workspace.
func workspaceDiscardNextCommand(code, source string, r executor.WorktreeRecord) []string {
	switch code {
	case WorkspaceDiscardUseReclaim:
		return []string{"weft", "workspace", "recovery-reclaim", r.WorkspaceID, "--root", source, "--expected-record", executor.ManagedWorktreeRecordDigest(r), "--discard"}
	case WorkspaceDiscardCompletedRun, WorkspaceDiscardDrainUnproven, WorkspaceDiscardUnsettledIneligible, WorkspaceRemovalUnresolved:
		return []string{"weft", "workspace", "recovery-list", "--root", source}
	default:
		return nil
	}
}

// confirmedTerminalKind reads the terminal operation's kind for diagnosis only.
// It is read-only and returns "" when no confirmed terminal is recorded; a read
// error is deliberately indistinguishable from absence because it only picks
// between two refusals.
func (s *Store) confirmedTerminalKind(ctx context.Context, g Grant) string {
	var kind string
	err := s.db.QueryRowContext(ctx, `
SELECT o.kind FROM adhoc_grants g
JOIN adhoc_operations o ON o.operation_id=g.terminal_operation_id AND o.lease_token=g.lease_token
WHERE g.lease_token=? AND o.state='confirmed'`, g.Run.Lease.Token).Scan(&kind)
	if err != nil {
		return ""
	}
	return kind
}

// discardDispositionRefusal classifies the first disposition check. A recorded
// completion is the completed-run leftover; every other rejected disposition is
// simply unsupported. The read-only terminal-kind query changes the label only.
func (s *Store) discardDispositionRefusal(ctx context.Context, g Grant, r executor.WorktreeRecord) error {
	if s.confirmedTerminalKind(ctx, g) == "complete" {
		return s.discardRefusal(WorkspaceDiscardCompletedRun, g, r)
	}
	return s.discardRefusal(WorkspaceDiscardDispositionUnsupported, g, r)
}

// pendingWorkspaceRemoval finds the earliest pending or uncertain reconcile
// operation for this workspace that is not the operation under evaluation. It
// is read-only and reports ok=false when no such operation exists.
func (s *Store) pendingWorkspaceRemoval(ctx context.Context, token, workspaceID, currentOpID string) (operationID, state string, ok bool) {
	err := s.db.QueryRowContext(ctx, `
SELECT o.operation_id, o.state
FROM adhoc_operations o
WHERE o.lease_token=? AND o.kind='reconcile' AND o.state IN ('pending','uncertain')
 AND o.operation_id<>?
 AND json_extract(CAST(o.payload AS TEXT),'$.value.workspace_id')=? 
 AND json_extract(CAST(o.payload AS TEXT),'$.value.action') IN ('discard_workspace','discard_inspection_workspace')
ORDER BY o.rowid LIMIT 1`, token, currentOpID, workspaceID).Scan(&operationID, &state)
	if err != nil {
		return "", "", false
	}
	return operationID, state, true
}

// classifyRemovalUnresolved converts a bare readiness ErrConflict into the typed
// refusal when an earlier removal operation is still pending or uncertain. It is
// read-only and returns err unchanged when no such operation exists, so check
// order and refuse/accept outcomes are unchanged.
func (s *Store) classifyRemovalUnresolved(ctx context.Context, g Grant, r executor.WorktreeRecord, currentOpID string, err error) error {
	if !errors.Is(err, ErrConflict) {
		return err
	}
	operationID, state, ok := s.pendingWorkspaceRemoval(ctx, g.Run.Lease.Token, r.WorkspaceID, currentOpID)
	if !ok {
		return err
	}
	return &WorkspaceDiscardRefusal{
		Code:   WorkspaceRemovalUnresolved,
		Reason: "an earlier removal of this workspace started and did not finish (operation " + operationID + " is " + state + "), and no supported command resumes it yet",
		Next:   workspaceDiscardNextCommand(WorkspaceRemovalUnresolved, g.SourceRoot, r),
	}
}
