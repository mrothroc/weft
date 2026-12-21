package service

import (
	"context"
	"encoding/json"
	"errors"
	"strings"

	wire "wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/timefmt"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/releasecode"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

type landAudit struct {
	Acceptance *wire.LandAcceptance `json:"acceptance,omitempty"`
	Version    int                  `json:"land_version"`
	Operation  string               `json:"operation_id"`
	Item       string               `json:"item_key"`
	Scope      wire.GitLandScope    `json:"scope"`
	Source     wire.GitLandSource   `json:"source"`
	LandReviewPin
	Run      releasecode.TaskRun `json:"run"`
	Commit   string              `json:"applied_commit_oid"`
	Tree     string              `json:"verified_tree_oid"`
	Policy   string              `json:"policy_digest"`
	Operator string              `json:"operator"`
}

// Operation IDs cover the store, so a scan scoped to this task alone would
// miss conflicting replays. The provider writer serializes lookup and append.
func findLandAudit(ctx context.Context, tx storage.Store, operation, task, summary string) (string, error) {
	const page = 128
	var id string
	for offset := 0; ; offset += page {
		logs, err := tx.ListWorkLogs(ctx, storage.WorkLogFilter{Limit: page, Offset: offset})
		if err != nil {
			return "", err
		}
		for _, log := range logs {
			var key struct {
				Version   int    `json:"land_version"`
				Operation string `json:"operation_id"`
			}
			if log.EventType != "progress" || json.Unmarshal([]byte(log.Summary), &key) != nil || key.Version != 1 || key.Operation != operation {
				continue
			}
			if id != "" || log.TaskID != task || log.Summary != summary {
				return "", errors.New("conflicting landing audit")
			}
			id = log.ID
		}
		if len(logs) < page {
			return id, nil
		}
	}
}

// RecordTaskLanding reconciles a confirmed Git write with a successful
// completion. No task transition or claim is authorized by this receipt.
func (s *TaskService) RecordTaskLanding(ctx context.Context, req wire.LandSettlementRequest, pin LandReviewPin, actor string) (string, error) {
	if strings.TrimSpace(actor) == "" || req.OperationID == "" {
		return "", errLandProof
	}
	var id string
	err := s.auditTransaction(ctx, func(tx storage.Store) error {
		task, err := tx.GetTask(ctx, pin.TaskID)
		if err != nil {
			return err
		}
		row, err := tx.GetReviewResult(ctx, pin.ReviewRef)
		if err != nil {
			return err
		}
		if row.TaskID != task.ID || row.Verdict != model.ReviewVerdictApproved {
			return errLandProof
		}
		proof, err := releasecode.DecodeTaskAttestation(row.EvidenceJSON)
		if err != nil {
			return err
		}
		a := proof.Attestation
		static, err := tx.GetReviewResult(ctx, a.StaticReviewID)
		if err != nil {
			return err
		}
		if _, err := landJudgment(*row, *static, proof, req.Source); err != nil {
			return err
		}
		if proof.Review.Validate(task.ProjectID, "") != nil || sameReviewer(proof.Review.Actor, a.Actor) {
			return errLandProof
		}
		bound := s.InTransaction(tx)
		var acceptance *wire.LandAcceptance
		if proof.Version == 2 {
			acceptance = &wire.LandAcceptance{ReviewRef: row.ID, Operation: a.OperationID, Reviewer: proof.Review.Actor, Kind: a.ReviewerKind, ReviewedAt: timefmt.Format(row.ReviewedAt), Stop: wire.LandReviewStop{Reason: a.Reason, Gate: a.Gate}, Waived: []string{}}
		}
		data, err := json.Marshal(landAudit{
			Version: 1, Operation: req.OperationID, Item: req.ItemKey, Scope: req.Scope,
			Source: req.Source, LandReviewPin: pin, Run: a.TaskRun, Acceptance: acceptance, Commit: req.AppliedCommitOID,
			Tree: req.VerifiedTreeOID, Policy: req.PolicyDigest, Operator: actor,
		})
		if err != nil {
			return err
		}
		summary := string(data)
		id, err = findLandAudit(ctx, tx, req.OperationID, task.ID, summary)
		if err != nil || id != "" {
			return err
		}
		run, err := bound.taskReviewRun(ctx, req.Scope.Project, task, a.RunID, proof.Review, proof.Version == 2)
		if err != nil {
			return err
		}
		if run != a.TaskRun {
			return errLandProof
		}
		blockers, err := bound.unfinishedImplementationBlockers(ctx, task.ID)
		if err != nil {
			return err
		}
		if len(blockers) > 0 {
			return errors.New("unfinished implementation blockers")
		}
		log, err := tx.CreateWorkLog(ctx, model.CreateWorkLog{TaskID: task.ID, AgentName: actor, EventType: "progress", Summary: summary})
		if err != nil {
			return err
		}
		id = log.ID
		return nil
	})
	if err != nil {
		return "", err
	}
	return id, nil
}
