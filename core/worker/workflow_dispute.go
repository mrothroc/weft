package worker

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
	"wefthq.dev/weft/core/jsonstrict"
	"wefthq.dev/weft/core/plugin/gatewire"
	"wefthq.dev/weft/core/process"
	coreresult "wefthq.dev/weft/core/result"
)

const (
	disputeOpen   = "<weft-gate-disputes>"
	disputeClose  = "</weft-gate-disputes>"
	disputeWindow = 64 << 10
	disputeSize   = 8 << 10
)

type gateRouteKey struct{}

type gateDisputeRoute struct {
	name     string
	selected string
	reported bool
}

func observeGateRoute(ctx context.Context, name string) context.Context {
	return context.WithValue(ctx, gateRouteKey{}, &gateDisputeRoute{name: name})
}

// RecordGateDisputeRoute reports the adapter's selection synchronously during
// RunGates. A transport retry replaces the previous attempt's selection.
func RecordGateDisputeRoute(ctx context.Context, name, selected string) {
	if r, _ := ctx.Value(gateRouteKey{}).(*gateDisputeRoute); r != nil && r.name == name {
		r.selected, r.reported = selected, true
	}
}

func observedGateRoute(ctx context.Context, name string) gateDisputeRoute {
	if r, _ := ctx.Value(gateRouteKey{}).(*gateDisputeRoute); r != nil && r.name == name {
		return *r
	}
	return gateDisputeRoute{}
}

func (r gateDisputeRoute) supportsDisputes() bool {
	// Direct runners without host routing retain the original dispatch contract.
	return !r.reported || r.selected == "review"
}

func (w *WorkflowRunner) matchesRejection(revision *workStageAttemptState) bool {
	source := w.lastRejectedGate
	return revision != nil && source.GateName == revision.lastGateName && source.FromState == revision.gateFrom && source.ToState == revision.gateTo
}

type workflowDispute struct {
	source              executor.GateEvaluationRecord
	request             executor.GateDisputeDispatch
	refusal             *executor.GateDisputeDiagnostic
	guard               *executor.GateDisputeGuard
	guardAcknowledged   bool
	guardPersisted      bool
	guardClearAttempted bool
	auditDone           bool
	targetAhead         bool
	escalate            bool
	resolved            bool
	reviewedHead        string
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
	source := w.lastRejectedGate
	if w.matchesRejection(revision) {
		if disputes := parseDisputes(block, source); len(disputes) != 0 {
			if !w.lastRejectedRoute.supportsDisputes() {
				w.dispute.refusal = &executor.GateDisputeDiagnostic{
					Code:     "DISPUTE_ROUTE_UNSUPPORTED",
					Message:  fmt.Sprintf("The %s route cannot evaluate disputes. Address the finding and rerun the gate.", w.lastRejectedRoute.selected),
					GateName: source.GateName, EvaluationID: source.EvaluationID, ProviderID: source.Provider,
				}
				return clean
			}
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
		d.ensureGuard()
		return executor.WithGateDisputeDispatch(ctx, &d.request)
	}
	return ctx
}

func (d *workflowDispute) ensureGuard() {
	if d.guard == nil && !d.guardAcknowledged {
		d.guard = &executor.GateDisputeGuard{
			SourceEvaluationID: d.source.EvaluationID,
			GateName:           d.source.GateName,
			FromState:          d.source.FromState,
			ToState:            d.source.ToState,
			Disputes:           cloneWorkflowDisputes(d.request.Disputes),
		}
		d.guardPersisted = false
	}
}

func cloneWorkflowDisputes(in []executor.GateDispute) []executor.GateDispute {
	out := make([]executor.GateDispute, len(in))
	for i, d := range in {
		d.Evidence = append([]executor.GateDisputeEvidence(nil), d.Evidence...)
		out[i] = d
	}
	return out
}

func (d *workflowDispute) activeGuard() *executor.GateDisputeGuard {
	if d.guard == nil || d.guardAcknowledged {
		return nil
	}
	return d.guard
}

func (d *workflowDispute) needsGuardClear() bool {
	return d.guard != nil && d.guardAcknowledged && !d.guardClearAttempted
}

func (d *workflowDispute) requiresEscalation() bool {
	return d.escalate
}

func (d *workflowDispute) resolve() {
	*d = workflowDispute{}
}

func disputeViolationForRef(source executor.GateEvaluationRecord, ref string) (gate.Violation, bool) {
	evaluation, index, _ := strings.Cut(ref, "/")
	n, err := strconv.Atoi(index)
	if evaluation != source.EvaluationID || err != nil || n < 1 || n > len(source.Violations) {
		return gate.Violation{}, false
	}
	return source.Violations[n-1], true
}

func containsDisputeViolation(violations []gate.Violation, want gate.Violation) bool {
	for _, got := range violations {
		if got == want {
			return true
		}
	}
	return false
}

func (d *workflowDispute) correlateAcknowledgements(record *executor.GateEvaluationRecord, skipped bool) map[string]coreresult.DisputeAcknowledgement {
	acks := record.DisputeAcknowledgements
	if len(acks) == 0 || skipped || record.Outcome == executor.GateEvaluationOutcomeNotApplicable ||
		record.Outcome == executor.GateEvaluationOutcomeUnavailable || record.Outcome == executor.GateEvaluationOutcomeError {
		return nil
	}
	requested := make(map[string]bool, len(d.request.Disputes))
	for _, item := range d.request.Disputes {
		requested[item.FindingRef] = true
	}
	provider := d.request.ProviderID
	if provider != "" {
		if d.source.Provider != "" && d.source.Provider != provider {
			return nil
		}
		if record.Provider != "" && record.Provider != provider {
			return nil
		}
	}
	if d.source.Provider != "" && record.Provider != "" && d.source.Provider != record.Provider {
		return nil
	}
	if len(acks) > len(d.request.Disputes) {
		return nil
	}
	expectedHead := record.ReviewedHead
	valid := make(map[string]coreresult.DisputeAcknowledgement, len(acks))
	for _, ack := range acks {
		if err := coreresult.ValidateDisputeAcknowledgements([]coreresult.DisputeAcknowledgement{ack}); err != nil {
			return nil
		}
		if !requested[ack.DisputeID] {
			return nil
		}
		if _, duplicate := valid[ack.DisputeID]; duplicate {
			return nil
		}
		if expectedHead != "" && ack.ReviewedHead != expectedHead {
			return nil
		}
		switch ack.Resolution {
		case coreresult.DisputeResolutionWithdrawn:
			original, ok := disputeViolationForRef(d.source, ack.DisputeID)
			if !ok || containsDisputeViolation(record.Violations, original) {
				return nil
			}
		case coreresult.DisputeResolutionUpheld:
			if record.Outcome != executor.GateEvaluationOutcomeRejected {
				return nil
			}
		default:
			return nil
		}
		valid[ack.DisputeID] = ack
	}
	return valid
}

func (d *workflowDispute) audit(record *executor.GateEvaluationRecord) {
	if d.refusal != nil {
		diagnostic := *d.refusal
		// A different gate can run first on the next attempt. Keep an
		// identified refusal tied to the rejection that prompted it.
		if diagnostic.EvaluationID == "" {
			diagnostic.GateName, diagnostic.EvaluationID = record.GateName, record.EvaluationID
		}
		record.DisputeDiagnostic = &diagnostic
		d.refusal = nil
		return
	}
	if len(d.request.Disputes) == 0 {
		return
	}
	target := d.targets(record.FromState, record.ToState, record.GateName)
	// An ordinary sibling rejection no longer prevents the target from running.
	if !target && d.targetAhead && record.Outcome == executor.GateEvaluationOutcomeRejected {
		return
	}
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
	diagnostic := &executor.GateDisputeDiagnostic{
		Code: "DISPUTE_NOT_EVALUATED", Message: message, ProviderID: d.request.ProviderID,
		GateName: d.source.GateName, EvaluationID: record.EvaluationID,
	}
	if d.reviewedHead == "" {
		d.reviewedHead = record.ReviewedHead
	}
	if !target {
		record.DisputeDiagnostic = diagnostic
		for _, item := range d.request.Disputes {
			record.Disputes = append(record.Disputes, executor.GateDisputeAudit{
				GateDispute: item, Delivery: delivery, EvaluationStatus: "not_evaluated",
			})
		}
		record.PolicyAction = "escalate"
		d.escalate, d.auditDone = true, true
		return
	}

	d.auditDone = true
	skipped := record.EvaluatedPass != nil && !*record.EvaluatedPass
	valid := d.correlateAcknowledgements(record, skipped)
	unresolved := false
	notEvaluated := false
	for _, item := range d.request.Disputes {
		audit := executor.GateDisputeAudit{GateDispute: item, Delivery: delivery}
		if ack, ok := valid[item.FindingRef]; ok {
			if ack.ReviewedHead != "" {
				d.reviewedHead = ack.ReviewedHead
				if record.ReviewedHead == "" {
					record.ReviewedHead = ack.ReviewedHead
				}
			}
			audit.ReviewedHead, audit.Resolution, audit.Reason = ack.ReviewedHead, ack.Resolution, ack.Reason
			if ack.Resolution == coreresult.DisputeResolutionWithdrawn {
				audit.EvaluationStatus = "withdrawn"
			} else {
				audit.EvaluationStatus = "upheld"
				unresolved = true
			}
		} else {
			audit.EvaluationStatus = "not_evaluated"
			unresolved, notEvaluated = true, true
		}
		record.Disputes = append(record.Disputes, audit)
	}
	if !unresolved {
		d.resolved = true
		d.escalate = false
		return
	}
	d.escalate = true
	if notEvaluated {
		record.DisputeDiagnostic = diagnostic
	}
	if record.Outcome == executor.GateEvaluationOutcomePassed || record.Outcome == executor.GateEvaluationOutcomeNotApplicable || record.PolicyAction == "pass" {
		record.Outcome = executor.GateEvaluationOutcomeError
		record.ErrorClass = "DISPUTE_NOT_EVALUATED"
		record.Passed, record.EvaluatedPass, record.NotApplicableGates = false, nil, nil
	}
	record.PolicyAction = "escalate"
}

func (w *WorkflowRunner) persistDisputeGuardClear(ctx context.Context, lease *executor.TaskLease, workspace *executor.Workspace, passed []gate.GateResult, output gate.StageOutput, attempt int, plan *gateSequencePlan) {
	if !w.dispute.needsGuardClear() {
		return
	}
	w.dispute.guardClearAttempted = true
	w.saveWorkflowCheckpoint(ctx, lease, workspace, passed, output, attempt, plan)
}

func findingRefsForRejection(source executor.GateEvaluationRecord, findings []gate.Violation) []string {
	if source.EvaluationID == "" || len(findings) == 0 || len(findings) != len(source.Violations) {
		return nil
	}
	refs := make([]string, len(findings))
	for i := range findings {
		if findings[i] != source.Violations[i] {
			return nil
		}
		refs[i] = fmt.Sprintf("%s/%d", source.EvaluationID, i+1)
	}
	return refs
}

func (w *WorkflowRunner) escalateDispute(ctx context.Context, lease *executor.TaskLease, workspace *executor.Workspace, def *process.ProcessDefinition, from, work, to string) error {
	state, handler := findEscalationState(def, from, work, to)
	if state == "" {
		state = firstNonEmpty(from, work, to)
	}
	metadata := buildStateEscalationMetadata(state, handler, workspace)
	metadata["evaluation_id"] = w.dispute.source.EvaluationID
	metadata["gate_name"] = w.dispute.source.GateName
	ids := make([]string, 0, len(w.dispute.request.Disputes))
	for _, item := range w.dispute.request.Disputes {
		ids = append(ids, item.FindingRef)
	}
	metadata["dispute_ids"] = strings.Join(ids, ",")
	if w.dispute.reviewedHead != "" {
		metadata["reviewed_head"] = w.dispute.reviewedHead
	}
	question := fmt.Sprintf("Review the unresolved dispute for gate %q in evaluation %s.", metadata["gate_name"], metadata["evaluation_id"])
	const reason = executor.EscalationReasonHumanReviewRequest
	p := executor.BuildEscalationPrompt(ctx, executor.EscalationPromptInput{Source: executor.DisputePrompt, Reason: reason, Gate: metadata["gate_name"], Detail: question})
	return w.escalateForHumanReview(ctx, lease, workspace, state, handler, reason, p.Question, p.Options, p.Metadata(metadata, reason))
}
