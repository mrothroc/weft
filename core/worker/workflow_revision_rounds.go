package worker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/internal/boundedtext"
	"wefthq.dev/weft/core/process"
)

type artifactFindingIdentity struct {
	rule, severity, anchor string
}

func artifactFindingIdentities(findings []executor.ArtifactFinding) map[artifactFindingIdentity]struct{} {
	keys := make(map[artifactFindingIdentity]struct{}, len(findings))
	for _, finding := range findings {
		rule := firstNonEmpty(strings.TrimSpace(finding.RuleID), strings.TrimSpace(finding.Category))
		key := artifactFindingIdentity{
			rule:     strings.ToLower(rule),
			severity: strings.ToLower(strings.TrimSpace(finding.Severity)),
			anchor:   strings.TrimSpace(finding.TargetAnchor),
		}
		if key.rule == "" || key.severity == "" || key.anchor == "" {
			return nil
		}
		keys[key] = struct{}{}
	}
	return keys
}

func sameArtifactFindings(a, b []executor.ArtifactFinding) bool {
	left := artifactFindingIdentities(a)
	return len(left) != 0 && maps.Equal(left, artifactFindingIdentities(b))
}

func artifactRevisionRounds(record executor.RunState, stage string, current executor.ArtifactAck) (round int, repeated bool, err error) {
	binding := current.Binding
	if binding.Visit == 0 || binding.Visit != uint64(len(record.StageVisits)) {
		return 0, false, errors.New("acknowledged artifact visit is not the last recorded visit")
	}
	var previous *executor.ArtifactAck
	for _, visit := range record.StageVisits {
		if visit.Stage != stage || visit.Status != "complete" {
			continue
		}
		var output struct {
			Data struct {
				Receipt *executor.ArtifactAck `json:"artifact_receipt"`
				Refusal *artifactRefusal      `json:"artifact_refusal"`
			}
		}
		if err := json.Unmarshal([]byte(visit.Output.Content), &output); err != nil {
			return 0, false, err
		}
		ack := output.Data.Receipt
		if refusal := output.Data.Refusal; refusal != nil {
			b := refusal.Binding
			if ack != nil || visit.Number >= binding.Visit || visit.IndependentOf == "" ||
				b.RunID != binding.RunID || b.WorkflowDigest != binding.WorkflowDigest || b.TaskRef != binding.TaskRef ||
				b.Visit != visit.Number || b.Stage != stage || b.Actor != visit.ActorRef ||
				b.Attempt != visit.Attempt || b.Generation != visit.Generation ||
				refusal.OperationKey == "" || refusal.InputDigest == "" || refusal.Reason != "ARTIFACT_VERDICT_INVALID" {
				return 0, false, errors.New("invalid artifact refusal in completed visit")
			}
			// Only an acknowledged decision can advance or break a run of rejections.
			continue
		}
		if ack == nil {
			return 0, false, errors.New("completed artifact visit lacks a receipt")
		}
		if visit.Number == binding.Visit && executor.ArtifactDigest(ack) != executor.ArtifactDigest(current) {
			return 0, false, errors.New("completed artifact visit differs from its acknowledgment")
		}
		if ack.Review != "revision_required" {
			previous = nil
			continue
		}
		if b := ack.Binding; b.RunID != binding.RunID || b.WorkflowDigest != binding.WorkflowDigest ||
			b.TaskRef != binding.TaskRef || b.Visit != visit.Number || b.Stage != stage ||
			ack.Phase != "publish" || !ack.LifecycleAcknowledged || !ack.LifecycleSatisfied || ack.Receipt == "" {
			return 0, false, errors.New("revision receipt does not belong to the completed visit")
		}
		round++
		if visit.Number == binding.Visit {
			repeated = previous != nil && previous.NextState == ack.NextState && sameArtifactFindings(previous.Findings, ack.Findings)
			return round, repeated, nil
		}
		previous = ack
	}
	return 0, false, errors.New("acknowledged artifact visit is missing from the run record")
}

func (w *WorkflowRunner) checkArtifactRevisionRounds(ctx context.Context, lease *executor.TaskLease, ws *executor.Workspace, def *process.ProcessDefinition, stage string, maxRounds int, data executor.ArtifactStageOutput) error {
	ack := data.Receipt
	_, record, err := w.stageRecord(ctx)
	if err != nil {
		return &executor.ArtifactRecoveryError{Err: err, OperationKey: ack.OperationKey, Receipt: &ack}
	}
	round, repeated, err := artifactRevisionRounds(record, stage, ack)
	if err != nil {
		return &executor.ArtifactRecoveryError{Err: err, OperationKey: ack.OperationKey, Receipt: &ack}
	}

	reason := "STAGE_REVISION_FINDINGS_REPEATED"
	if round >= maxRounds {
		reason = "STAGE_REVISION_ROUND_LIMIT"
	} else if !repeated {
		return nil
	}
	if err := w.finalizer.Check(ctx, nil); err != nil {
		return err
	}
	state, handler := findEscalationState(def, stage)
	if state == "" {
		state, handler = stage, "artifact_hook"
	}
	metadata := buildStateEscalationMetadata(state, handler, ws)
	metadata["round_stage"] = stage
	metadata["round_count"] = strconv.Itoa(round)
	metadata["round_limit"] = strconv.Itoa(maxRounds)
	metadata["repeated_findings"] = strconv.FormatBool(repeated)
	metadata["artifact_visit"] = strconv.FormatUint(ack.Binding.Visit, 10)
	metadata["reason"] = reason
	question := artifactRoundQuestion(ctx, data, round, maxRounds, reason, metadata)
	return w.escalateForHumanReview(ctx, lease, ws, state, handler, reason, question, nil, metadata)
}

func artifactRoundQuestion(ctx context.Context, data executor.ArtifactStageOutput, round, maxRounds int, reason string, metadata map[string]string) string {
	ref, revision := data.Receipt.StoredRef, data.Receipt.Revision
	if len(data.Inputs) == 1 {
		ref, revision = data.Inputs[0].StoredRef, data.Inputs[0].Revision
	}
	metadata["artifact_ref"], metadata["artifact_revision"] = ref, revision

	findings := slices.Clone(data.Receipt.Findings)
	if findings == nil {
		for _, message := range data.Receipt.Feedback {
			findings = append(findings, executor.ArtifactFinding{Message: message})
		}
	}
	for i := range findings {
		f := &findings[i]
		for _, field := range []*string{&f.Message, &f.Severity, &f.Category, &f.Recommendation, &f.RuleID, &f.TargetAnchor} {
			*field = executor.SanitizeFinding(ctx, *field)
		}
	}
	encoded, _ := json.Marshal(findings)
	metadata["artifact_findings"] = string(encoded)
	messages := make([]string, 0, len(findings))
	for _, finding := range findings {
		messages = append(messages, strings.TrimSpace(finding.Severity+" "+finding.Message))
	}
	cause := "the stage reached its round limit"
	if reason == "STAGE_REVISION_FINDINGS_REPEATED" {
		cause = "the same findings recurred"
	}
	action := "Which findings or prerequisites should be addressed, or should the work be rescoped or closed?"
	prefix := fmt.Sprintf("Artifact %s@%s, round %d/%d: %s. %s Open findings: ",
		ref, revision, round, maxRounds, cause, action)
	const maxQuestionBytes = 512
	const details = " Full findings and exact artifact reference are in the escalation metadata."
	question, truncated := boundedtext.Normalize(prefix+strings.Join(messages, " | "), maxQuestionBytes)
	if truncated {
		refExcerpt, _ := boundedtext.Normalize(ref, 72)
		revisionExcerpt, _ := boundedtext.Normalize(revision, 72)
		prefix = fmt.Sprintf("Artifact %s@%s, round %d/%d: %s. %s Open findings: ",
			refExcerpt, revisionExcerpt, round, maxRounds, cause, action)
		question, _ = boundedtext.Normalize(prefix+strings.Join(messages, " | "), maxQuestionBytes-len(details))
		question += details
	}
	return question
}
