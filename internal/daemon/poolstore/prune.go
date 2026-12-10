package poolstore

import (
	"context"
	"database/sql"
	"errors"
	"strconv"
	"strings"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/timefmt"
)

// WorktreeClearance begins a live exclusion over a worktree path while the
// pool decides whether the tree may be removed. Begin returns a non-empty
// reason (and a nil hold) when the record is not clear. On clear, PruneWorktree
// always ends the hold after the decision.
type WorktreeClearance interface {
	Begin(ctx context.Context, record executor.WorktreeRecord) (hold WorktreeClearanceHold, reason string, err error)
}

// WorktreeClearanceHold is one live exclusion. Remaining is measured on the
// holder's monotonic clock from the moment the request was sent, so a plugin's
// own expiry timestamp never drives the core deadline. End is owner-fenced and
// idempotent.
type WorktreeClearanceHold interface {
	Remaining() time.Duration
	End(ctx context.Context) error
}

const (
	// pruneRemoveBound is the maximum time Remove may run once the decision to
	// remove is made. It matches the local worker's worktreePruneBudget.
	pruneRemoveBound = 10 * time.Second
	// pruneClearanceMargin keeps the plugin hold live past the removal bound.
	pruneClearanceMargin = 15 * time.Second
	// pruneWriterBound is how long PruneWorktree may hold the SQLite writer: the
	// whole immediate attempt, including removal, rather than writerTimeout.
	pruneWriterBound = pruneRemoveBound + writerTimeout
	// WorktreeClearanceTTL is the live-hold duration the pool asks the plugin
	// for, exported for the plugin-backed client.
	WorktreeClearanceTTL = 2 * time.Minute
)

// pruneAttemptHook is a test seam. When non-nil it is consulted for each
// immediate attempt and phase ("begin" or "remove"). Tests use it to inject a
// retryable contention after Begin but before Remove, or after Remove. It is
// nil in production.
var pruneAttemptHook func(attempt int, phase string) error

type PruneRequest struct {
	Record    executor.WorktreeRecord
	Root      string
	Now       time.Time
	Clearance WorktreeClearance
	Restore   func(context.Context, PreEntryDecision) (bool, error)
	Remove    func(context.Context) error
}

type PruneResult struct {
	Reason  string
	Removed bool
}

var errCheckedWorktreeRemoval = errors.New("checked worktree removal failed")

// PruneWorktree holds the SQLite writer from the first authority read through
// checked tree removal. The workspace host can finalize after successful commit.
func (s *Store) PruneWorktree(ctx context.Context, req PruneRequest) (result PruneResult, resultErr error) {
	if req.Root == "" {
		return PruneResult{Reason: "empty-root"}, errors.New("worktree prune requires an authoritative source root")
	}
	if req.Remove == nil || req.Clearance == nil {
		return PruneResult{Reason: "invalid-callback"}, errors.New("worktree prune requires clearance and removal checks")
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	record := req.Record
	ref, known := record.LeaseReference()
	held := record.ExternalEffectHeld()
	holdResult := PruneResult{Reason: "external-effect-hold"}
	if !known || record.RunID == "" {
		if held {
			return holdResult, nil
		}
		return PruneResult{Reason: "legacy-record"}, nil
	}
	blocked := held && (!record.EntryClosed || record.OwnerVerifiedPreEntry != nil || record.RecoveryCause != "" ||
		record.ExternalEffect == nil || record.ExternalEffect.Status != "unstarted")
	generation, err := strconv.ParseInt(ref.Generation, 10, 64)
	if err != nil || generation <= 0 {
		if blocked {
			return holdResult, nil
		}
		return PruneResult{Reason: "invalid-generation"}, nil
	}
	var identity pruneWorktreeIdentity
	defer func() {
		if resultErr != nil {
			original := resultErr.Error()
			if message := redactPruneIdentity(original, ref.Token, identity.grantToken.String); message != original {
				resultErr = redactedPruneError{message: message, cause: resultErr}
			}
		}
	}()
	root, err := executor.CanonicalWorktreePath(req.Root)
	if err != nil || record.SourceRoot != root {
		if blocked {
			return holdResult, nil
		}
		return PruneResult{Reason: "source-conflict"}, err
	}
	if held {
		var reason string
		identity, reason, err = lookupPruneWorktree(ctx, s.db, record, ref, generation)
		if reason != "" {
			return PruneResult{Reason: reason}, err
		}
		if err != nil || blocked {
			return holdResult, err
		}
		return s.restorePrunePreEntry(ctx, req, ref, root)
	}

	var removeErr error
	var hold WorktreeClearanceHold
	tookHold, removeInvoked := false, false
	attempt := 0
	err = s.immediateWithin(ctx, pruneWriterBound, func(ctx context.Context, conn *sql.Conn) error {
		attempt++
		// A previous attempt may already have invoked Remove. The external
		// effect must not run again, and its outcome is unknown, so the retried
		// attempt reports the checked-removal failure the runner already treats
		// as "do not finalize".
		if removeInvoked {
			return errCheckedWorktreeRemoval
		}
		// A previous attempt took a hold but never reached Remove. Release it
		// before taking a fresh one, or the plugin answers "clearance-held".
		if tookHold {
			endCtx, cancelEnd := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
			endErr := hold.End(endCtx)
			cancelEnd()
			if endErr != nil {
				return endErr
			}
			hold, tookHold = nil, false
		}
		var reason string
		var err error
		identity, reason, err = lookupPruneWorktree(ctx, conn, record, ref, generation)
		if err == nil && reason == "" {
			hold, reason, err = checkPruneWorktree(ctx, conn, req, ref, identity, generation)
			tookHold = hold != nil
		}
		result.Reason = reason
		if reason != "" || err != nil {
			return err
		}
		if hook := pruneAttemptHook; hook != nil {
			if fault := hook(attempt, "begin"); fault != nil {
				return fault
			}
		}
		removeCtx, cancelRemove := context.WithTimeout(ctx, pruneRemoveBound)
		defer cancelRemove()
		if removeErr = req.Remove(removeCtx); removeErr != nil {
			// The host may have started removal. A callback's SQLite contention
			// must not cause immediate to run the external effect again.
			return errCheckedWorktreeRemoval
		}
		removeInvoked = true
		if hook := pruneAttemptHook; hook != nil {
			if fault := hook(attempt, "remove"); fault != nil {
				return fault
			}
		}
		return nil
	})
	if removeErr != nil {
		err = errors.Join(err, removeErr)
	}
	if err != nil && result.Reason == "" {
		result.Reason = "prune-error"
	}
	result.Removed = err == nil && result.Reason == ""
	// Always release the hold after the decision, even when Remove failed or
	// the caller's context ended, so the plugin can expire it on its own clock.
	// An End failure alone never flips a successful removal to failed.
	if hold != nil {
		endCtx, cancelEnd := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		err = errors.Join(err, hold.End(endCtx))
		cancelEnd()
	}
	return result, err
}

func (s *Store) restorePrunePreEntry(ctx context.Context, req PruneRequest, ref executor.LeaseRef, root string) (PruneResult, error) {
	held := PruneResult{Reason: "external-effect-hold"}
	if req.Restore == nil {
		return held, nil
	}
	record := req.Record
	d, found, err := s.PendingPreEntryDecision(ctx, ref, record.RunID, record.RootDir)
	if err == nil && !found {
		d, found, err = s.PreEntryDecision(ctx, ref, record.RunID, root, record.RootDir)
	}
	if err != nil || !found {
		return held, err
	}
	if d.ProjectRoot != root {
		return held, ErrConflict
	}
	if restored, err := req.Restore(ctx, d); err != nil || !restored {
		return held, err
	}
	if _, err := s.ConsumePreEntryDecision(ctx, ref, record.RunID, d); err != nil {
		return held, err
	}
	// Removal compares the whole discovery snapshot under the lock. The next
	// pass must discover the updated record before using the restored proof.
	return PruneResult{Reason: "pre-entry-proof-restored"}, nil
}

func redactPruneIdentity(message, rowKey, grantToken string) string {
	for _, token := range []string{rowKey, grantToken} {
		if token != "" {
			message = strings.ReplaceAll(message, token, "[redacted]")
		}
	}
	return message
}

type redactedPruneError struct {
	message string
	cause   error
}

func (e redactedPruneError) Error() string { return e.message }
func (e redactedPruneError) Unwrap() error { return e.cause }

type pruneWorktreeIdentity struct {
	rowKey, status                string
	grantToken, expiry, retiredAt sql.NullString
	currentGeneration             int64
}

func lookupPruneWorktree(ctx context.Context, reader runReader, record executor.WorktreeRecord, ref executor.LeaseRef, generation int64) (pruneWorktreeIdentity, string, error) {
	var identity pruneWorktreeIdentity
	var task string
	err := reader.QueryRowContext(ctx, `SELECT r.row_key,r.status,COALESCE(r.task_ref,''),g.lease_token,g.expires_at,g.retired_at,
		COALESCE(current_grant.generation,0) FROM pool_runs r
		LEFT JOIN pool_grants g ON g.run_id=r.run_id AND g.generation=?
		LEFT JOIN pool_grants current_grant ON current_grant.run_id=r.run_id AND current_grant.retired_at IS NULL
		WHERE r.run_id=?`, generation, record.RunID).
		Scan(&identity.rowKey, &identity.status, &task, &identity.grantToken, &identity.expiry, &identity.retiredAt, &identity.currentGeneration)
	if errors.Is(err, sql.ErrNoRows) {
		// A row key still owned by the pool cannot identify an orphan.
		var knownToken bool
		err = reader.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM pool_runs WHERE row_key=?)`, ref.Token).Scan(&knownToken)
		if knownToken {
			return identity, "queue-scope-conflict", err
		}
		return identity, "", err
	}
	if err != nil {
		return identity, "", err
	}
	if identity.rowKey != ref.Token || task != record.TaskID || !identity.grantToken.Valid {
		return identity, "queue-scope-conflict", nil
	}
	return identity, "", nil
}

func checkPruneWorktree(ctx context.Context, conn *sql.Conn, req PruneRequest, ref executor.LeaseRef, identity pruneWorktreeIdentity, generation int64) (WorktreeClearanceHold, string, error) {
	record := req.Record
	var held bool
	err := conn.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM pool_runs r
		JOIN pool_process_holds h ON h.run_row=r.row_key WHERE r.run_id=? AND h.capacity_state='held')`, record.RunID).Scan(&held)
	if err != nil {
		return nil, "", err
	}
	if held {
		return nil, "process-drain-hold", nil
	}
	if executor.WorktreeRecordActivityStale(record.RootDir) {
		return nil, "active-unknown", nil
	}
	var live bool
	err = conn.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM pool_grants
		WHERE run_id=? AND retired_at IS NULL AND expires_at>?)`, record.RunID, timefmt.Format(req.Now)).Scan(&live)
	if err != nil {
		return nil, "", err
	}
	if live {
		return nil, "live-lease", nil
	}
	if record.LastRenewalServerTime.IsZero() || record.LastRenewalServerTime.After(req.Now) ||
		record.HeartbeatInterval <= 0 || record.HeartbeatInterval > time.Duration(1<<62-1) {
		return nil, "invalid-activity", nil
	}

	absent := identity.rowKey == ""
	if !absent {
		unsettled, err := unsettledWorktreeOperation(ctx, conn, identity.rowKey, generation)
		if err != nil {
			return nil, "", err
		}
		if unsettled {
			return nil, "external-effect-hold", nil
		}
	}

	deadline, parseErr := timefmt.Parse(identity.expiry.String)
	expired := identity.expiry.Valid && parseErr == nil && !deadline.After(req.Now)
	orphan := absent || (expired && req.Now.Sub(record.LastRenewalServerTime) > 2*record.HeartbeatInterval)
	status := identity.status
	terminal := status == "completed" || status == "failed" || status == "cancelled"
	verified := record.PreEntryDiscardVerified()
	verifiedPredecessor := verified && identity.currentGeneration > generation
	verifiedPending := verified && status == "pending" && (identity.retiredAt.Valid || expired)
	positive := record.RecoveryDisposition == executor.WorktreeCleanupReady ||
		(record.RecoveryDisposition == executor.WorktreeInspectionOnly && verified)
	unpublished := record.State == "allocating" && record.RecoveryDisposition == executor.WorktreeUnpublished
	differentGeneration := identity.currentGeneration > 0 && identity.currentGeneration != generation
	deferred := (absent || terminal || verifiedPredecessor || verifiedPending) && positive
	unpublishedReleased := unpublished && (terminal || differentGeneration)
	if !orphan && !deferred && !unpublishedReleased {
		return nil, "not-expired-and-idle", nil
	}
	if !positive && !unpublished {
		if record.State == "allocating" {
			return nil, "ambiguous-allocation", nil
		}
		return nil, "recovery-unsettled", nil
	}
	hold, reason, err := req.Clearance.Begin(ctx, record)
	if reason != "" || err != nil {
		if reason == "" {
			reason = "inspection-hold"
		}
		return nil, redactPruneIdentity(reason, ref.Token, identity.grantToken.String), err
	}
	if hold == nil {
		return nil, "inspection-hold", errors.New("worktree clearance returned no hold")
	}
	if hold.Remaining() < pruneRemoveBound+pruneClearanceMargin {
		return hold, "clearance-deadline", nil
	}
	if verified && !absent {
		if _, err := conn.ExecContext(ctx, `DELETE FROM pool_external_effect_pre_entry_decisions WHERE `+preEntryDecisionKey+
			` AND project_root=? AND worktree_path=?`,
			record.RunID, identity.grantToken.String, generation, record.SourceRoot, record.RootDir); err != nil {
			return hold, "", err
		}
	}
	return hold, "", nil
}
