package service

import (
	"context"
	"strings"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/releasecode"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
	"wefthq.dev/weft/plugins/weft-local/internal/taskaudit"
	"wefthq.dev/weft/plugins/weft-local/internal/taskworkflow"
)

// taskReviewRun joins the latest status transition (which names the Git
// result) to the signed effect (which names the actor and run attempt).
// Never infer either fact from engine output or a cleared live claim.
func (s *TaskService) taskReviewRun(ctx context.Context, root string, task *model.Task, runID string, e releasecode.TaskEvidence) (releasecode.TaskRun, error) {
	var empty releasecode.TaskRun
	missing := codeAttestRefusal("completion_unavailable", "require the current unlocked successful task completion and its signed result receipt", model.ErrConflict)
	tx := s.inTransaction
	if task.CompletedAt == nil || task.LockedBy != "" || task.ClaimedBy != "" || task.ClaimedAt != nil {
		return empty, missing
	}
	lock, err := sqlite.ReadCompletionLock(ctx, tx, task.ID)
	if err != nil {
		return empty, err
	}
	if lock != nil {
		return empty, missing
	}
	def, err := s.completionDefinition(ctx, task)
	if err != nil {
		return empty, err
	}
	if def == nil || !taskworkflow.IsSuccess(def, string(task.Status)) {
		return empty, missing
	}
	rows, err := tx.ListStatusTransitions(ctx, storage.StatusLogFilter{TaskID: task.ID, Descending: true, Limit: 1})
	if err != nil {
		return empty, err
	}
	if len(rows) != 1 {
		return empty, missing
	}
	h := rows[0]
	if h.ID == "" || h.TaskID != task.ID || h.FromStatus == h.ToStatus || h.ToStatus != string(task.Status) || h.ChangedAt.Before(*task.CompletedAt) || strings.TrimSpace(h.ChangedBy) == "" ||
		h.ActionAudit == nil || h.ActionAudit.Event != taskaudit.EndEvent || h.ActionAudit.Run == nil {
		return empty, missing
	}
	run := h.ActionAudit.Run
	if run.RunID != runID || run.ResultBranch == "" || run.ResultBaseCommit != e.Base || run.ResultHeadCommit != e.Commit {
		return empty, missing
	}
	receipt, err := sqlite.TaskCompletionReceipt(ctx, tx, task.ID, runID)
	if err != nil {
		return empty, codeAttestRefusal("completion_receipt_unavailable", err.Error(), model.ErrConflict)
	}
	storeID, err := sqlite.AdhocStoreID(ctx, tx)
	if err != nil {
		return empty, err
	}
	attachment := daemonproto.AdhocAttachmentScope{Audience: "weft-local", ProviderNamespace: "local:" + storeID, StoreID: storeID, ProviderPartition: "local", SourceRoot: root}
	if receipt.Scope.Attachment() != attachment || receipt.Run.Placement != "adhoc" || receipt.Run.Attempt == 0 || strings.TrimSpace(receipt.OperationID) == "" || receipt.ActorID != h.ChangedBy ||
		sqlite.CheckAdhocTaskScope(ctx, tx, receipt.Scope) != nil {
		return empty, missing
	}
	return releasecode.TaskRun{HistoryID: h.ID, RunID: runID, Attempt: receipt.Run.Attempt, OperationID: receipt.OperationID, Scope: receipt.Scope, Actor: receipt.ActorID, Ref: run.ResultBranch}, nil
}

func checkTaskReviewRefs(ctx context.Context, e releasecode.TaskEvidence, run releasecode.TaskRun) error {
	head, err := releasecode.Head(ctx, e.Root)
	if err != nil || head != e.Commit {
		return codeAttestRefusal("head_changed", "restore the reviewed checkout at the retained head", model.ErrConflict)
	}
	ref := executor.WorkspaceResultRef{RepositoryCommonDir: e.Request.Repository, Branch: run.Ref, BaseCommit: e.Base, HeadCommit: e.Commit}
	if err := executor.ValidateWorkspaceResultRef(ctx, &ref); err != nil {
		return codeAttestRefusal("result_changed", err.Error(), model.ErrConflict)
	}
	return nil
}
