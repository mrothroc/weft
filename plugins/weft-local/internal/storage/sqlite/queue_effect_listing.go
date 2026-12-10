package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"path/filepath"
	"strconv"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

// ListWorkspaceRecoveryHolds reads custody by original source without inspecting
// runtime evidence or depending on the task row's continued existence.
func (s *SQLiteStore) ListWorkspaceRecoveryHolds(ctx context.Context, source string) ([]daemonproto.WorkspaceRecoveryHold, error) {
	if !filepath.IsAbs(source) {
		return nil, errors.New("recovery listing requires a source checkout")
	}
	physical := storage.CanonicalQueueRoot(source)
	rows, err := s.db.QueryContext(ctx, `SELECT id,task_id,COALESCE(run_id,''),project_root,external_effect_recovery_reason,external_effect_recovery_grant
		FROM task_queue WHERE external_effect_recovery_state='held' ORDER BY run_id,run_attempt,id`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	result := []daemonproto.WorkspaceRecoveryHold{}
	for rows.Next() {
		var row daemonproto.WorkspaceRecoveryHold
		var id string
		var reason, saved sql.NullString
		if err := rows.Scan(&id, &row.TaskID, &row.RunID, &row.SourceRoot, &reason, &saved); err != nil {
			return nil, err
		}
		// Historical holds can retain the alias used when they were queued.
		// Keep that value for the saved grant's exact provenance check below.
		if !storage.LeaseRootAdmits(physical, row.SourceRoot) &&
			!storage.LeaseRootAdmits(physical, storage.CanonicalQueueRoot(row.SourceRoot)) {
			continue
		}
		row.Reason = reason.String
		if !daemonproto.ValidWorkspaceRecoveryReason(row.Reason) {
			row.Reason = "hold_reason_unavailable"
		}
		var grant effectRetiredGrant
		if json.Unmarshal([]byte(saved.String), &grant) == nil && grant.Source == row.SourceRoot && grant.QueueID == id &&
			grant.RunID == row.RunID && grant.TaskID == row.TaskID && grant.Generation > 0 {
			if grant.Attempt != nil && *grant.Attempt > 0 {
				row.Attempt = grant.Attempt
			}
			row.LeaseGeneration = strconv.FormatInt(grant.Generation, 10)
			row.LeaseFingerprint, _ = daemonproto.OutsideDecisionLeaseDigest("workspace_recovery", executor.LeaseRef{Token: id, Generation: row.LeaseGeneration})
			if grant.Host != nil {
				if host, err := daemonproto.DecodeProcessHostIdentity([]byte(*grant.Host)); err == nil {
					row.Host = &host
				}
			}
			if grant.RuntimeLocator != nil && daemonproto.ValidWorkspaceRecoveryPath(*grant.RuntimeLocator) {
				row.RuntimeLocator = *grant.RuntimeLocator
			}
		}
		if !daemonproto.ValidWorkspaceRecoveryPath(row.SourceRoot) {
			row.SourceRoot = ""
		}
		result = append(result, row)
	}
	return result, rows.Err()
}
