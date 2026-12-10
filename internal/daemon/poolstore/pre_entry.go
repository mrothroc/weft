package poolstore

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strconv"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/timefmt"
)

// PreEntryDecision is the durable proof for one retired or expired acquisition
// and one worktree path. The grant tuple is kept with the proof for exact consumption.
type PreEntryDecision struct {
	Attempt      uint64
	ProjectRoot  string
	WorktreePath string
	grantJSON    string
}

type preEntryGrant struct {
	RunID           string  `json:"run_id"`
	LeaseToken      string  `json:"lease_token"`
	Generation      int64   `json:"generation"`
	WorkerID        string  `json:"worker_id"`
	SessionInstance string  `json:"session_instance"`
	ProjectRoot     string  `json:"project_root"`
	ExpiresAt       string  `json:"expires_at"`
	RetiredAt       *string `json:"retired_at"`
}

const preEntryDecisionKey = `run_id=? AND lease_token=? AND generation=?`

const worktreeGrantJoin = `FROM pool_runs r JOIN pool_grants g ON g.run_id=r.run_id`
const worktreeGrantKey = `r.row_key=? AND r.run_id=? AND g.generation=?`

// PreEntryDecision proves and persists pre-entry under the same writer
// reservation used by entry, launch recording, and grant issuance.
func (s *Store) PreEntryDecision(ctx context.Context, ref executor.LeaseRef, runID, projectRoot, worktreePath string) (PreEntryDecision, bool, error) {
	generation, err := strconv.ParseInt(ref.Generation, 10, 64)
	if err != nil || generation <= 0 || !validText(runID, ref.Token, projectRoot, worktreePath) {
		return PreEntryDecision{}, false, nil
	}
	d := PreEntryDecision{ProjectRoot: projectRoot, WorktreePath: worktreePath}
	// The worker carries a row key, while process holds look up the proof
	// using the private grant credential.
	var proven bool
	err = s.immediate(ctx, func(ctx context.Context, conn *sql.Conn) error {
		proven = false
		offer := Offer{
			Run:   Run{RowKey: ref.Token},
			Grant: Grant{GrantIdentity: GrantIdentity{RunID: runID, Generation: generation}},
		}
		g := &offer.Grant
		var retiredAt *string
		var scanned Grant
		err := conn.QueryRowContext(ctx, `SELECT g.lease_token,g.attempt,g.worker_id,g.session_instance,g.expires_at,g.retired_at `+
			worktreeGrantJoin+` WHERE `+worktreeGrantKey+` AND (g.retired_at IS NOT NULL OR g.expires_at<=?)`,
			ref.Token, runID, generation, timefmt.Format(s.now())).
			Scan(&g.LeaseToken, &scanned.Attempt, &g.WorkerID, &g.SessionInstance, &g.ExpiresAt, &retiredAt)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		// The grant tuple proves and fences on the stored pool_grants.attempt
		// column; keep that as the sole Attempt source for the guard.
		g.Attempt = scanned.Attempt
		_, entered, err := grantEntry(ctx, conn, offer)
		if err != nil || entered {
			return err
		}
		if err := verifyNoProcessLaunch(ctx, conn, offer); err != nil {
			if errors.Is(err, ErrConflict) {
				return nil
			}
			return err
		}
		if unsettled, err := unsettledWorktreeOperation(ctx, conn, offer.Run.RowKey, generation); err != nil || unsettled {
			return err
		}
		raw, err := json.Marshal(preEntryGrant{
			RunID: runID, LeaseToken: g.LeaseToken, Generation: generation, WorkerID: g.WorkerID,
			SessionInstance: g.SessionInstance, ProjectRoot: projectRoot, ExpiresAt: g.ExpiresAt, RetiredAt: retiredAt,
		})
		if err != nil {
			return err
		}
		d.Attempt = scanned.Attempt
		d.grantJSON = string(raw)
		saved, found, err := readPreEntryDecision(ctx, conn, ref, runID, generation)
		if err != nil {
			return err
		}
		if found {
			if saved != d {
				return ErrConflict
			}
		} else if _, err := conn.ExecContext(ctx, `INSERT INTO pool_external_effect_pre_entry_decisions
			(run_id,lease_token,generation,project_root,worktree_path,grant_json) VALUES(?,?,?,?,?,?)`,
			runID, g.LeaseToken, generation, projectRoot, worktreePath, d.grantJSON); err != nil {
			return err
		}
		proven = true
		return nil
	})
	if err != nil || !proven {
		return PreEntryDecision{}, false, err
	}
	return d, true, nil
}

// PendingPreEntryDecision loads the proof saved for this exact worktree.
func (s *Store) PendingPreEntryDecision(ctx context.Context, ref executor.LeaseRef, runID, worktreePath string) (PreEntryDecision, bool, error) {
	generation, err := strconv.ParseInt(ref.Generation, 10, 64)
	if err != nil || generation <= 0 || !validText(runID, ref.Token, worktreePath) {
		return PreEntryDecision{}, false, nil
	}
	d, found, err := readPreEntryDecision(ctx, s.db, ref, runID, generation)
	if err != nil || !found || d.WorktreePath != worktreePath {
		return PreEntryDecision{}, false, err
	}
	return d, true, nil
}

func readPreEntryDecision(ctx context.Context, reader runReader, ref executor.LeaseRef, runID string, generation int64) (PreEntryDecision, bool, error) {
	var d PreEntryDecision
	err := reader.QueryRowContext(ctx, `SELECT g.attempt,d.project_root,d.worktree_path,d.grant_json `+worktreeGrantJoin+`
		JOIN pool_external_effect_pre_entry_decisions d ON d.run_id=g.run_id AND d.lease_token=g.lease_token AND d.generation=g.generation
		WHERE `+worktreeGrantKey, ref.Token, runID, generation).
		Scan(&d.Attempt, &d.ProjectRoot, &d.WorktreePath, &d.grantJSON)
	if errors.Is(err, sql.ErrNoRows) {
		return PreEntryDecision{}, false, nil
	}
	return d, err == nil, err
}

// ConsumePreEntryDecision removes only the exact proof the workspace host used.
func (s *Store) ConsumePreEntryDecision(ctx context.Context, ref executor.LeaseRef, runID string, d PreEntryDecision) (bool, error) {
	generation, err := strconv.ParseInt(ref.Generation, 10, 64)
	if err != nil || generation <= 0 || !validText(runID, ref.Token) {
		return false, nil
	}
	var consumed bool
	err = s.immediate(ctx, func(ctx context.Context, conn *sql.Conn) error {
		result, err := conn.ExecContext(ctx, `DELETE FROM pool_external_effect_pre_entry_decisions
			WHERE run_id=? AND generation=? AND lease_token=(SELECT g.lease_token `+worktreeGrantJoin+
			` WHERE `+worktreeGrantKey+` AND g.attempt=?)
			AND project_root=? AND worktree_path=? AND grant_json=?`,
			runID, generation, ref.Token, runID, generation, d.Attempt, d.ProjectRoot, d.WorktreePath, d.grantJSON)
		if err != nil {
			return err
		}
		count, err := result.RowsAffected()
		consumed = count == 1
		return err
	})
	return consumed && err == nil, err
}

func unsettledWorktreeOperation(ctx context.Context, conn *sql.Conn, rowKey string, generation int64) (bool, error) {
	var unsettled bool
	err := conn.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM pool_operations
		WHERE run_row=? AND generation=? AND settled_at IS NULL)`, rowKey, generation).Scan(&unsettled)
	return unsettled, err
}
