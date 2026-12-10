package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

var _ storage.WorktreeDecisionRecoveryReader = (*txStore)(nil)

func (t *txStore) InspectWorktreeDecisionRecovery(ctx context.Context, record executor.WorktreeRecord) (out storage.WorktreeDecisionRecovery, err error) {
	if !t.decisionMode {
		return out, errors.New("native worktree recovery requires owner composition")
	}
	namespace, err := queueDedupNamespace(ctx, t.tx)
	if err != nil {
		return out, err
	}
	root, err := executor.CanonicalWorktreePath(t.projectRoot)
	if err != nil {
		return out, err
	}
	if record.SourceRoot != root {
		return out, errors.New("native worktree recovery root mismatch")
	}
	want, err := executor.CanonicalWorktreePath(record.RootDir)
	if err != nil {
		return out, err
	}
	// Materialize identifiers and close the cursor before repository reads. The
	// store has one connection, and the writer remains reserved throughout.
	rows, err := t.tx.QueryContext(ctx, `SELECT id FROM task_decisions WHERE provider_namespace=? AND repo_root=? ORDER BY id`, namespace, t.projectRoot)
	if err != nil {
		return out, err
	}
	var ids []string
	for rows.Next() {
		var id string
		if err = rows.Scan(&id); err != nil {
			_ = rows.Close()
			return out, err
		}
		ids = append(ids, id)
	}
	err = rows.Err()
	closeErr := rows.Close()
	if err != nil {
		return out, err
	}
	if closeErr != nil {
		return out, closeErr
	}
	found := false
	for _, id := range ids {
		stored, e := t.ReadTaskDecision(ctx, id)
		if e != nil {
			return out, e
		}
		if stored.ProviderNamespace != namespace || stored.RepoRoot != t.projectRoot {
			return out, errors.New("decision recovery scope conflict")
		}
		d := stored.Decision
		path := d.WorktreePath
		metadataPath := d.Metadata["worktree_path"]
		if path == "" {
			path = metadataPath
		}
		sameTask := d.EntityRef == record.TaskID
		sameRun := false
		if stored.Source != nil {
			run, _, _ := stored.Source.RunIdentity()
			sameRun = run == record.RunID
		}
		if path == "" {
			if sameTask || sameRun {
				return recoveryHold("ambiguous-decision-reference"), nil
			}
			continue
		}
		if !filepath.IsAbs(path) {
			return recoveryHold("ambiguous-decision-reference"), nil
		}
		canonical, e := executor.CanonicalWorktreePath(path)
		if e != nil {
			if sameTask {
				return recoveryHold("ambiguous-decision-reference"), nil
			}
			return out, e
		}
		if metadataPath != "" {
			if !filepath.IsAbs(metadataPath) {
				return recoveryHold("ambiguous-decision-reference"), nil
			}
			other, e := executor.CanonicalWorktreePath(metadataPath)
			if e != nil {
				return recoveryHold("ambiguous-decision-reference"), nil
			}
			if other != canonical {
				if sameTask || sameRun || canonical == want || other == want {
					return recoveryHold("conflicting-decision-reference"), nil
				}
			}
		}
		if canonical != want {
			if sameRun {
				return recoveryHold("conflicting-decision-reference"), nil
			}
			continue
		}
		if !sameTask {
			return recoveryHold("conflicting-decision-task"), nil
		}
		found = true
		if d.ResolvedAt == nil {
			return recoveryHold("pending-decision"), nil
		}
	}
	out.InspectionReleased = found
	var claims int
	if err = t.tx.QueryRowContext(ctx, `SELECT count(*) FROM decision_consumption_claims WHERE provider_namespace=? AND repo_root=? AND task_id=? AND state IN ('reserved','bound','accepted')`, namespace, t.projectRoot, record.TaskID).Scan(&claims); err != nil {
		return out, err
	}
	if claims != 0 {
		return recoveryHold("decision-consumption-hold"), nil
	}
	// Receipt existence alone is insufficient: only an exact matching immutable
	// publication discharges this provider's selection uncertainty. No core ACK
	// or current grant is inferred from historical evidence.
	rows, err = t.tx.QueryContext(ctx, `SELECT receipt FROM decision_selection_authorizations WHERE provider_namespace=? AND repo_root=?`, namespace, t.projectRoot)
	if err != nil {
		return out, err
	}
	var receipts [][]byte
	for rows.Next() {
		var raw []byte
		if err = rows.Scan(&raw); err != nil {
			_ = rows.Close()
			return out, err
		}
		receipts = append(receipts, raw)
	}
	err = rows.Err()
	closeErr = rows.Close()
	if err != nil {
		return out, err
	}
	if closeErr != nil {
		return out, closeErr
	}
	for _, raw := range receipts {
		selected, e := daemonproto.DecodeOutsideDecisionSelectionReceipt(raw)
		if e != nil {
			return out, e
		}
		source := selected.Source
		if source.Admission == nil || source.Namespace() != namespace || source.Admission.RepoRoot != t.projectRoot {
			return out, fmt.Errorf("selection recovery scope conflict")
		}
		run, _, _ := source.RunIdentity()
		if source.Entity() != record.TaskID && run != record.RunID {
			continue
		}
		if source.Entity() != record.TaskID {
			return recoveryHold("conflicting-selection-task"), nil
		}
		published, e := t.ReadDecisionPublication(ctx, namespace, selected.OutcomeID)
		if errors.Is(e, sql.ErrNoRows) {
			return recoveryHold("selected-unpublished-outcome"), nil
		}
		if e != nil {
			return out, e
		}
		digest, e := daemonproto.OutsideDecisionSourceDigest(source)
		if e != nil {
			return out, e
		}
		if published.ProviderNamespace != namespace || published.OutcomeID != selected.OutcomeID || published.SourceBindingDigest != digest || published.SelectedEventID != selected.EventID || published.RequestDigest != selected.PublicationDigest || published.EntityRef != source.Entity() {
			return recoveryHold("conflicting-publication-evidence"), nil
		}
	}
	return out, nil
}
func recoveryHold(reason string) storage.WorktreeDecisionRecovery {
	return storage.WorktreeDecisionRecovery{RecoveryHeld: true, Reason: reason}
}
