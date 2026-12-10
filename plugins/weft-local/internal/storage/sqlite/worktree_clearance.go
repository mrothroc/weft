package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/timefmt"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

// ErrWorktreeClearanceHeld refuses a new reference to a worktree path while the
// core pool holds a live exclusion on it. It is the sentinel callers match with
// errors.Is; the message is descriptive only.
var ErrWorktreeClearanceHeld = errors.New("worktree clearance held")

// ErrWorktreeClearanceOwner refuses ending a hold under a different owner. The
// row is left untouched so the holder can still release it.
var ErrWorktreeClearanceOwner = errors.New("worktree clearance owner mismatch")

const (
	minWorktreeClearanceTTL = time.Second
	maxWorktreeClearanceTTL = 10 * time.Minute
)

// WorktreeClearanceRequest is one begin request from the core pool prune. The
// owner is the pool's fence on the hold; RepoRoot is carried for validation
// only and never stored.
type WorktreeClearanceRequest struct {
	HoldID        string
	Owner         string
	TaskID        string
	RunID         string
	WorkspacePath string
	RepoRoot      string
	TTL           time.Duration
}

func (req WorktreeClearanceRequest) validate() error {
	for _, field := range []struct{ name, value string }{
		{"hold id", req.HoldID},
		{"owner", req.Owner},
		// A core-pool taskless run has no task id; the path key still fences it.
		{"run id", req.RunID},
		{"workspace path", req.WorkspacePath},
		{"repo root", req.RepoRoot},
	} {
		if field.value == "" {
			return fmt.Errorf("worktree clearance %s required: %w", field.name, model.ErrInvalid)
		}
	}
	if req.TTL < minWorktreeClearanceTTL || req.TTL > maxWorktreeClearanceTTL {
		return fmt.Errorf("worktree clearance ttl %s outside [%s,%s]: %w", req.TTL, minWorktreeClearanceTTL, maxWorktreeClearanceTTL, model.ErrInvalid)
	}
	return nil
}

// liveWorktreeClearanceHold is the ONE place the store decides whether a path is
// under a live clearance hold. Begin uses it to detect contention; the
// reference writers use it to refuse. An expired row is not live.
func liveWorktreeClearanceHold(ctx context.Context, q queueSQL, canonicalPath string, now time.Time) (holdID, owner string, live bool, err error) {
	err = q.QueryRowContext(ctx, `SELECT hold_id, owner FROM worktree_clearance_holds
		WHERE workspace_path=? AND expires_at > ?`, canonicalPath, timefmt.Format(now)).Scan(&holdID, &owner)
	if errors.Is(err, sql.ErrNoRows) {
		return "", "", false, nil
	}
	if err != nil {
		return "", "", false, err
	}
	return holdID, owner, true, nil
}

// liveWorktreeClearanceFor reports whether a NEW reference to (path, taskID) is
// under a live hold. Both writer rules live here so the two writers cannot
// drift: a path-bearing reference matches a live hold on the canonical path; a
// path-less, unparseable or uncanonicalizable reference matches a live hold for
// the same task. This mirrors worktreeRecoveryReferences exactly, including its
// task-keyed fallback for a reference that names no usable path.
func liveWorktreeClearanceFor(ctx context.Context, q queueSQL, path, taskID string, now time.Time) (live bool, err error) {
	if path != "" {
		if canonical, cerr := executor.CanonicalWorktreePath(path); cerr == nil {
			_, _, held, err := liveWorktreeClearanceHold(ctx, q, canonical, now)
			return held, err
		}
	}
	if taskID == "" {
		return false, nil
	}
	var one int
	err = q.QueryRowContext(ctx, `SELECT 1 FROM worktree_clearance_holds WHERE task_id=? AND expires_at > ? LIMIT 1`,
		taskID, timefmt.Format(now)).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, nil
}

// BeginWorktreeClearance takes a live exclusion on the canonical worktree path
// for the duration of TTL. It runs inside one writer transaction: the live-hold
// check, the recovery-reference check and the row write commit together, so a
// reference can never slip between the check and the hold.
func (s *SQLiteStore) BeginWorktreeClearance(ctx context.Context, req WorktreeClearanceRequest) (clear bool, reason string, expiresAt time.Time, err error) {
	if err := req.validate(); err != nil {
		return false, "", time.Time{}, err
	}
	// A hold is only meaningful for the store's own project. Refuse a request
	// naming any other repository so a caller cannot fence a foreign tree.
	canonicalRepo, err := executor.CanonicalWorktreePath(req.RepoRoot)
	if err != nil {
		return false, "", time.Time{}, fmt.Errorf("canonicalize repo root: %w", model.ErrInvalid)
	}
	if s.projectRoot == "" {
		return false, "", time.Time{}, fmt.Errorf("worktree clearance store has no project root: %w", model.ErrInvalid)
	}
	canonicalStoreRoot, err := executor.CanonicalWorktreePath(s.projectRoot)
	if err != nil {
		return false, "", time.Time{}, fmt.Errorf("canonicalize store project root: %w", model.ErrInvalid)
	}
	if canonicalRepo != canonicalStoreRoot {
		return false, "", time.Time{}, fmt.Errorf("worktree clearance repo root %q is not the store project root: %w", req.RepoRoot, model.ErrInvalid)
	}
	canonical, err := executor.CanonicalWorktreePath(req.WorkspacePath)
	if err != nil {
		return false, "", time.Time{}, fmt.Errorf("canonicalize worktree path: %w", err)
	}
	now := time.Now().UTC()
	expires := now.Add(req.TTL)
	err = s.WithTx(ctx, func(scoped storage.Store) error {
		tx, ok := scoped.(*txStore)
		if !ok {
			return errors.New("worktree clearance requires a write transaction")
		}
		holdID, owner, live, e := liveWorktreeClearanceHold(ctx, tx.tx, canonical, now)
		if e != nil {
			return e
		}
		if live {
			if holdID != req.HoldID {
				clear, reason = false, "clearance-held"
				return nil
			}
			if owner != req.Owner {
				return fmt.Errorf("worktree clearance hold %s: %w", req.HoldID, ErrWorktreeClearanceOwner)
			}
		}
		held, e := worktreeRecoveryReferences(ctx, tx.tx, executor.WorktreeRecord{TaskID: req.TaskID, RootDir: canonical})
		if e != nil {
			return e
		}
		if held {
			clear, reason = false, "recovery-reference"
			return nil
		}
		if _, e := tx.tx.ExecContext(ctx, `INSERT OR REPLACE INTO worktree_clearance_holds
		 (hold_id,workspace_path,task_id,run_id,owner,acquired_at,expires_at) VALUES(?,?,?,?,?,?,?)`,
			req.HoldID, canonical, req.TaskID, req.RunID, req.Owner, timefmt.Format(now), timefmt.Format(expires)); e != nil {
			return fmt.Errorf("persist worktree clearance hold: %w", e)
		}
		clear, reason, expiresAt = true, "", expires
		return nil
	})
	if err != nil {
		return false, "", time.Time{}, err
	}
	return clear, reason, expiresAt, nil
}

// EndWorktreeClearance releases the hold only when both identity and owner
// match. A missing row is idempotent; a mismatched owner leaves the row for the
// holder.
func (s *SQLiteStore) EndWorktreeClearance(ctx context.Context, holdID, owner string) error {
	if holdID == "" || owner == "" {
		return fmt.Errorf("worktree clearance end requires hold id and owner: %w", model.ErrInvalid)
	}
	return s.WithTx(ctx, func(scoped storage.Store) error {
		tx, ok := scoped.(*txStore)
		if !ok {
			return errors.New("worktree clearance requires a write transaction")
		}
		result, err := tx.tx.ExecContext(ctx, `DELETE FROM worktree_clearance_holds WHERE hold_id=? AND owner=?`, holdID, owner)
		if err != nil {
			return err
		}
		deleted, err := result.RowsAffected()
		if err != nil {
			return err
		}
		if deleted == 1 {
			return nil
		}
		var existingOwner string
		err = tx.tx.QueryRowContext(ctx, `SELECT owner FROM worktree_clearance_holds WHERE hold_id=?`, holdID).Scan(&existingOwner)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		return fmt.Errorf("worktree clearance hold %s: %w", holdID, ErrWorktreeClearanceOwner)
	})
}
