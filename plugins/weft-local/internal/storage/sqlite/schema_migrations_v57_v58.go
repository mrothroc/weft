package sqlite

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
	"time"
	"wefthq.dev/weft/plugins/weft-local/internal/review"

	"wefthq.dev/weft/core/timefmt"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
)

const designApprovalCutoverKey = "design_attestation_cutover_v58"

const designAttestationSchemaDDL = `
CREATE TABLE design_review_attestations (
 sequence INTEGER PRIMARY KEY AUTOINCREMENT,
 id TEXT NOT NULL UNIQUE,
 task_id TEXT NOT NULL REFERENCES tasks(id) ON DELETE CASCADE,
 design_id TEXT NOT NULL REFERENCES designs(id) ON DELETE CASCADE,
 structural_review_id TEXT NOT NULL REFERENCES review_results(id),
 reviewer_id TEXT NOT NULL CHECK(length(trim(reviewer_id)) > 0),
 reviewer_kind TEXT NOT NULL CHECK(reviewer_kind IN ('agent','human')),
 verdict TEXT NOT NULL CHECK(verdict IN ('APPROVED','NEEDS_REVISION')),
 findings_json TEXT NOT NULL,
 design_content_sha TEXT NOT NULL CHECK(length(design_content_sha) = 64),
 design_updated_at TEXT NOT NULL,
 applied_design_updated_at TEXT NOT NULL,
 design_author TEXT NOT NULL,
 task_claimant TEXT NOT NULL DEFAULT '',
 created_at TEXT NOT NULL
);
CREATE INDEX idx_design_attestations_revision ON design_review_attestations(design_id, design_updated_at, sequence DESC);
CREATE INDEX idx_design_attestations_task ON design_review_attestations(task_id, sequence DESC);
CREATE UNIQUE INDEX idx_design_attestations_approved_revision ON design_review_attestations(design_id, design_updated_at) WHERE verdict = 'APPROVED';
CREATE TABLE design_approval_grandfathers (
 task_id TEXT PRIMARY KEY REFERENCES tasks(id) ON DELETE CASCADE,
 design_id TEXT NOT NULL UNIQUE REFERENCES designs(id) ON DELETE CASCADE,
 approval_source TEXT NOT NULL CHECK(approval_source = 'legacy_grandfathered'),
 cutover_schema_version INTEGER NOT NULL CHECK(cutover_schema_version = 58),
 legacy_review_id TEXT NOT NULL REFERENCES review_results(id),
 design_content_sha TEXT NOT NULL CHECK(length(design_content_sha) = 64),
 design_updated_at TEXT NOT NULL,
 design_author TEXT NOT NULL,
 task_status_at_cutover TEXT NOT NULL,
 task_updated_at_at_cutover TEXT NOT NULL,
 qualified_stage_log_id TEXT NOT NULL DEFAULT '',
 grandfathered_at TEXT NOT NULL
);
`

func migrateV57ToV58(tx *sql.Tx) error {
	var existing int
	if err := tx.QueryRow(`SELECT count(*) FROM _weft_meta WHERE key=?`, designApprovalCutoverKey).Scan(&existing); err != nil {
		return fmt.Errorf("checking design approval cutover: %w", err)
	}
	if existing != 0 {
		// The cutover is authoritative even if a cohabiting host has stamped
		// the schema version back. Preserve it and never recreate or re-enroll.
		return nil
	}
	if _, err := tx.Exec(designAttestationSchemaDDL); err != nil {
		return fmt.Errorf("creating design attestation tables: %w", err)
	}
	// Read candidates before issuing nested queries on the transaction.
	rows, err := tx.Query(`SELECT tasks.id,tasks.status,tasks.updated_at,designs.id,designs.content,designs.author,designs.updated_at
 FROM tasks JOIN designs ON designs.task_id=tasks.id WHERE designs.status='approved' ORDER BY tasks.id`)
	if err != nil {
		return fmt.Errorf("reading grandfather candidates: %w", err)
	}
	type candidate struct{ task, status, taskUpdated, design, content, author, designUpdated string }
	var candidates []candidate
	for rows.Next() {
		var c candidate
		if err := rows.Scan(&c.task, &c.status, &c.taskUpdated, &c.design, &c.content, &c.author, &c.designUpdated); err != nil {
			_ = rows.Close() // Preserve the authoritative scan error.
			return err
		}
		candidates = append(candidates, c)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close() // Preserve the authoritative iteration error.
		return err
	}
	if err := rows.Close(); err != nil {
		return err
	}
	ctx := context.Background()
	cutover := model.DesignApprovalCutover{Kind: "design_attestation_cutover", Version: 1, SchemaVersion: 58, Mode: "upgrade", CreatedAt: timefmt.Format(time.Now())}
	for _, c := range candidates {
		eligible, stage, err := grandfatherPhase(ctx, tx, c.task, c.status)
		if err != nil {
			return err
		}
		if !eligible || strings.TrimSpace(c.content) == "" {
			continue
		}
		reviewID, err := latestLegacyDesignApproval(ctx, tx, c.task)
		if err != nil {
			return fmt.Errorf("checking legacy design approval for task %s: %w", c.task, err)
		}
		if reviewID == "" {
			continue
		}
		designUpdated, err := timefmt.Parse(c.designUpdated)
		if err != nil {
			return fmt.Errorf("invalid grandfather design timestamp: %w", err)
		}
		taskUpdated, err := timefmt.Parse(c.taskUpdated)
		if err != nil {
			return fmt.Errorf("invalid grandfather task timestamp: %w", err)
		}
		if _, err := tx.Exec(`INSERT INTO design_approval_grandfathers
 (task_id,design_id,approval_source,cutover_schema_version,legacy_review_id,design_content_sha,design_updated_at,design_author,task_status_at_cutover,task_updated_at_at_cutover,qualified_stage_log_id,grandfathered_at)
 VALUES(?,?,'legacy_grandfathered',58,?,?,?,?,?,?,?,?)`,
			c.task, c.design, reviewID, fmt.Sprintf("%x", sha256.Sum256([]byte(c.content))), timefmt.Format(designUpdated), c.author, c.status, timefmt.Format(taskUpdated), stage, cutover.CreatedAt); err != nil {
			return fmt.Errorf("recording grandfathered design: %w", err)
		}
		cutover.EnrolledCount++
	}
	return recordDesignApprovalCutover(tx, cutover)
}

func recordDesignApprovalCutover(tx *sql.Tx, cutover model.DesignApprovalCutover) error {
	raw, err := json.Marshal(cutover)
	if err != nil {
		return err
	}
	_, err = tx.Exec(`INSERT INTO _weft_meta(key,value) VALUES(?,?)`, designApprovalCutoverKey, string(raw))
	if err != nil {
		return fmt.Errorf("recording design approval cutover: %w", err)
	}
	return nil
}

func grandfatherPhase(ctx context.Context, q querier, task, status string) (bool, string, error) {
	direct := false
	switch status {
	case "ready_for_implementation", "in_progress", "verified", "reviewing", "completed":
		direct = true
	case "claimed", "blocked", "waiting_for_human", "escalated":
	default:
		return false, "", nil
	}
	var stageID sql.NullString
	var stageRow, resetRow sql.NullInt64
	err := q.QueryRowContext(ctx, `SELECT
 (SELECT id FROM task_status_log WHERE task_id=? AND to_status IN ('ready_for_implementation','in_progress','verified','reviewing','completed') ORDER BY rowid DESC LIMIT 1),
 (SELECT max(rowid) FROM task_status_log WHERE task_id=? AND to_status IN ('ready_for_implementation','in_progress','verified','reviewing','completed')),
 (SELECT max(rowid) FROM task_status_log WHERE task_id=? AND to_status IN ('todo','needs_design','design_ready'))`, task, task, task).Scan(&stageID, &stageRow, &resetRow)
	if err != nil {
		return false, "", fmt.Errorf("checking grandfather design phase: %w", err)
	}
	return direct || (stageRow.Valid && (!resetRow.Valid || stageRow.Int64 > resetRow.Int64)), stageID.String, nil
}

// Legacy generic reviews may have no evidence or untyped metadata. Any typed
// receipt is excluded, so structural/override markers can never enroll here.
func legacyDesignEvidence(evidence string) (bool, error) {
	if strings.TrimSpace(evidence) == "" {
		return true, nil
	}
	kind, err := review.DecodeDesignEvidenceKind(evidence)
	if err != nil {
		return false, err
	}

	return kind == "", nil
}

func latestLegacyDesignApproval(ctx context.Context, q querier, task string) (string, error) {
	rows, err := q.QueryContext(ctx, `SELECT id,evidence_json FROM review_results WHERE task_id=? AND review_type='design' AND verdict='approved' ORDER BY rowid DESC`, task)
	if err != nil {
		return "", err
	}
	defer func() { _ = rows.Close() }() // Rows.Err below preserves query failures.
	for rows.Next() {
		var id, evidence string
		if err := rows.Scan(&id, &evidence); err != nil {
			return "", err
		}
		eligible, err := legacyDesignEvidence(evidence)
		if err != nil {
			return "", err
		}
		if eligible {
			return id, nil
		}
	}
	return "", rows.Err()
}
