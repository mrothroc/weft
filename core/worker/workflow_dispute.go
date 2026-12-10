package worker

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"strconv"
	"strings"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/jsonstrict"
	"wefthq.dev/weft/core/plugin/gatewire"
	"wefthq.dev/weft/core/process"
)

const (
	disputeOpen   = "<weft-gate-disputes>"
	disputeClose  = "</weft-gate-disputes>"
	disputeWindow = 64 << 10
	disputeSize   = 8 << 10
)

type workflowDispute struct {
	source  executor.GateEvaluationRecord
	request executor.GateDisputeDispatch
	refusal *executor.GateDisputeDiagnostic
}

type disputeBlock struct {
	present bool
	body    string
}

// stripDisputeBlock scans only complete marker lines in the bounded output
// suffix. Preserve the bytes after the block, including an adjacent final
// no-change declaration. A malformed block is removed without trusting its JSON.
func stripDisputeBlock(output string) (string, disputeBlock) {
	start := max(0, len(output)-disputeWindow)
	if start > 0 && output[start-1] != '\n' {
		next := strings.IndexByte(output[start:], '\n')
		if next < 0 {
			return output, disputeBlock{}
		}
		start += next + 1
	}
	first, body, close, end := -1, -1, -1, -1
	markers, lastOpen := 0, -1
	offset := start
scan:
	for line := range strings.SplitAfterSeq(output[start:], "\n") {
		switch strings.TrimSuffix(strings.TrimSuffix(line, "\n"), "\r") {
		case disputeOpen:
			lastOpen = offset
			if first < 0 {
				first, body = offset, offset+len(line)
			}
			markers++
		case disputeClose:
			if first < 0 {
				first = start
			}
			close, end = offset, offset+len(line)
			markers++
		case "<weft-no-change>":
			if markers > 0 {
				// Keep the no-change declaration's exact bytes.
				break scan
			}
		}
		offset += len(line)
	}
	if markers == 0 {
		return output, disputeBlock{}
	}
	block := disputeBlock{present: true}
	if close >= 0 && body >= 0 && markers == 2 && close >= body {
		tail := output[end:]
		if strings.TrimSpace(tail) == "" || strings.HasPrefix(tail, "<weft-no-change>\n") || strings.HasPrefix(tail, "<weft-no-change>\r\n") {
			block.body = output[body:close]
		}
	}
	if end < first || close < lastOpen {
		end = offset
	}
	return output[:first] + output[end:], block
}

func parseDisputes(block disputeBlock, source executor.GateEvaluationRecord) []executor.GateDispute {
	var submission struct {
		Version  int             `json:"version"`
		Disputes json.RawMessage `json:"disputes"`
	}
	if jsonstrict.Decode([]byte(block.body), &submission, jsonstrict.WithMaxBytes(disputeSize), jsonstrict.WithMaxDepth(8)) != nil ||
		submission.Version != 1 || source.EvaluationID == "" {
		return nil
	}
	disputes, err := gatewire.DecodeDisputes(submission.Disputes)
	if err != nil {
		return nil
	}
	seen := make(map[string]bool, len(disputes))
	for _, d := range disputes {
		evaluation, index, _ := strings.Cut(d.FindingRef, "/")
		n, err := strconv.Atoi(index)
		if evaluation != source.EvaluationID || err != nil || n > len(source.Violations) || seen[d.FindingRef] {
			return nil
		}
		seen[d.FindingRef] = true
	}
	return disputes
}

func checkpointDisputeRefusal() *executor.GateDisputeDiagnostic {
	return &executor.GateDisputeDiagnostic{
		Code:    "DISPUTE_CHECKPOINT_UNSUPPORTED",
		Message: "Gate finding disputes are unavailable for runs with checkpoint replay",
	}
}

func (w *WorkflowRunner) consumeDisputeOutput(ctx context.Context, output any, revision *workStageAttemptState) any {
	text, ok := output.(string)
	if !ok {
		return output
	}
	clean, block := stripDisputeBlock(text)
	if !block.present {
		return output
	}
	if len(w.dispute.request.Disputes) != 0 {
		return clean
	}
	if w.checkpointStore != nil {
		w.dispute.refusal = checkpointDisputeRefusal()
		slog.WarnContext(ctx, w.dispute.refusal.Message, "code", w.dispute.refusal.Code)
		return clean
	}
	source := w.lastRejectedGate
	if revision != nil && source.GateName == revision.lastGateName && source.FromState == revision.gateFrom && source.ToState == revision.gateTo {
		if disputes := parseDisputes(block, source); len(disputes) != 0 {
			w.dispute.source = source
			w.dispute.request = executor.GateDisputeDispatch{GateName: source.GateName, Disputes: disputes}
			return clean
		}
	}
	w.dispute.refusal = &executor.GateDisputeDiagnostic{Code: "DISPUTE_INVALID", Message: "Invalid gate finding dispute block or finding reference"}
	return clean
}

func (d *workflowDispute) targets(from, to, name string) bool {
	return len(d.request.Disputes) != 0 && d.source.GateName == name && d.source.FromState == from && d.source.ToState == to
}

func (d *workflowDispute) gateContext(ctx context.Context, from, to, name string) context.Context {
	if d.targets(from, to, name) {
		return executor.WithGateDisputeDispatch(ctx, &d.request)
	}
	return ctx
}

func (d *workflowDispute) audit(record *executor.GateEvaluationRecord) {
	if d.refusal != nil {
		diagnostic := *d.refusal
		diagnostic.GateName, diagnostic.EvaluationID = record.GateName, record.EvaluationID
		record.DisputeDiagnostic = &diagnostic
		d.refusal = nil
		return
	}
	if len(d.request.Disputes) == 0 {
		return
	}
	target := d.targets(record.FromState, record.ToState, record.GateName)
	if !target && (record.Outcome == executor.GateEvaluationOutcomePassed || record.Outcome == executor.GateEvaluationOutcomeNotApplicable || record.PolicyAction == "pass") {
		return
	}
	delivery := "unsent"
	message := "The disputed gate did not receive the dispute"
	if d.request.ProviderID != "" {
		delivery = "attempted"
		message = "The provider did not evaluate the dispute"
	}
	if d.request.Responded {
		delivery = "sent"
	}
	record.DisputeDiagnostic = &executor.GateDisputeDiagnostic{
		Code: "DISPUTE_NOT_EVALUATED", Message: message, ProviderID: d.request.ProviderID,
		GateName: d.source.GateName, EvaluationID: record.EvaluationID,
	}
	for _, item := range d.request.Disputes {
		record.Disputes = append(record.Disputes, executor.GateDisputeAudit{
			GateDispute: item, Delivery: delivery, EvaluationStatus: "not_evaluated",
		})
	}
	if target {
		if record.Outcome == executor.GateEvaluationOutcomePassed || record.Outcome == executor.GateEvaluationOutcomeNotApplicable {
			record.Outcome = executor.GateEvaluationOutcomeError
			record.ErrorClass = record.DisputeDiagnostic.Code
			record.Passed, record.EvaluatedPass, record.NotApplicableGates = false, nil, nil
		}
		record.PolicyAction = "escalate"
	}
}

func (w *WorkflowRunner) escalateDispute(ctx context.Context, lease *executor.TaskLease, workspace *executor.Workspace, def *process.ProcessDefinition, from, work, to string) error {
	state, handler := findEscalationState(def, from, work, to)
	if state == "" {
		state = firstNonEmpty(from, work, to)
	}
	metadata := buildStateEscalationMetadata(state, handler, workspace)
	metadata["evaluation_id"] = w.dispute.source.EvaluationID
	metadata["gate_name"] = w.dispute.source.GateName
	question := fmt.Sprintf("Review the unresolved dispute for gate %q in evaluation %s.", metadata["gate_name"], metadata["evaluation_id"])
	return w.escalateForHumanReview(ctx, lease, workspace, state, handler, executor.EscalationReasonHumanReviewRequest, question, nil, metadata)
}
