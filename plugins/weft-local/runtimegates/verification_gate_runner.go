package runtimegates

import (
	"context"
	"errors"
	"fmt"

	"wefthq.dev/weft/core/execproc"
	coreGate "wefthq.dev/weft/core/gate"
	coreresult "wefthq.dev/weft/core/result"
	"wefthq.dev/weft/internal/process"
	"wefthq.dev/weft/internal/procidentity"
	verifygate "wefthq.dev/weft/plugins/weft-local/gates/verification"
	"wefthq.dev/weft/plugins/weft-local/internal/gatecache"
	"wefthq.dev/weft/plugins/weft-local/internal/gatecatalog"
	"wefthq.dev/weft/plugins/weft-local/internal/gates/remedy"
	"wefthq.dev/weft/plugins/weft-local/internal/gates/runevidence"
	internalreview "wefthq.dev/weft/plugins/weft-local/internal/review"
	"wefthq.dev/weft/plugins/weft-local/review"
	"wefthq.dev/weft/plugins/weft-local/workflow"
)

// VerificationGateRunner runs the build-test verification gate locally.
type VerificationGateRunner struct {
	projectRoot string
	cache       gatecache.Provider
}

// WithManagedCache binds the registry provider before serving any requests.
func (r *VerificationGateRunner) WithManagedCache(cache gatecache.Provider) *VerificationGateRunner {
	r.cache = cache
	return r
}

// NewVerificationGateRunner creates a runner for the given project root.
func NewVerificationGateRunner(projectRoot string) *VerificationGateRunner {
	return &VerificationGateRunner{projectRoot: projectRoot}
}

// AsLocalGateFunc returns a LocalGateFunc that handles the "verification" gate locally.
// For any other gate name, it returns handled=false so the orchestrator falls through.
//
// LocalGateFunc returns *coreresult.Result — the domain-neutral envelope.
// We build a review.ReviewResult internally (the canonical SDLC review DTO)
// and lift it into the neutral envelope via review.ToCoreResult so the rich
// Findings / Score / Disposition shape rides in Result.Details for downstream
// decoders. The deterministic verifygate.BuildTestGate still returns
// []internalgate.Finding, so we convert findings field-by-field via local
// literals here. JSON wire bytes are unchanged because the two struct
// families share an identical layout.
func (r *VerificationGateRunner) AsLocalGateFunc() process.LocalGateFunc {
	return func(ctx context.Context, gateName string, artifact any) (*coreresult.Result, bool, error) {
		if gateName != "verification" {
			return nil, false, nil
		}

		evaluation, decision, err := r.check(ctx, artifact)
		if err != nil {
			return nil, true, err
		}

		if evaluation.NotApplicable {
			return &coreresult.Result{GateName: gateName, Reason: verifygate.ErrNotApplicable.Error(), NotApplicable: true}, true, nil
		}
		findings := evaluation.Findings
		disposition, summary, passed := evaluatedVerificationOutcome(evaluation)
		if !decision.Managed {
			findings = append(findings, internalreview.Finding{Category: "standalone_check_verdict", Severity: "INFO", Message: gatecatalog.StandaloneVerdictLabel, Recommendation: new("")})
		}
		rr := review.ReviewResult{
			Source:      "verification",
			Disposition: disposition,
			Summary:     summary,
			Findings:    convertFindings(findings),
		}

		cr, err := review.ToCoreResult(rr, "verification")
		if err != nil {
			return nil, true, fmt.Errorf("encoding verification result: %w", err)
		}
		cr.EvaluationSkipped = passed && !evaluation.CheckSucceeded
		cr.Evidence = evaluation.Evidence
		cr.Diagnostic = verificationDiagnostic(evaluation, decision, passed)
		return &cr, true, nil
	}
}

// RunLocal runs the verification gate and returns a core/gate result.
// Used by workergates.PluginGateRunnerAdapter's local-gate path.
func (r *VerificationGateRunner) RunLocal(ctx context.Context, gateName string, output coreGate.StageOutput) (*coreGate.GateResult, error) {
	evaluation, decision, err := r.check(ctx, output.Data)
	if err != nil {
		return nil, err
	}

	if evaluation.NotApplicable {
		return &coreGate.GateResult{GateName: gateName, Reason: verifygate.ErrNotApplicable.Error(), NotApplicable: true}, nil
	}
	_, summary, passed := evaluatedVerificationOutcome(evaluation)
	gr := &coreGate.GateResult{
		GateName:          gateName,
		Passed:            passed,
		Reason:            summary,
		Diagnostic:        verificationDiagnostic(evaluation, decision, passed),
		EvaluationSkipped: passed && !evaluation.CheckSucceeded,
		Evidence:          evaluation.Evidence,
	}

	for _, f := range evaluation.Findings {
		rem := f.Remedy
		if rem == nil || !rem.Valid() {
			rem = remedy.DefaultForGate(gateName)
		}
		gr.Violations = append(gr.Violations, coreGate.Violation{
			Type:        f.Category,
			Description: f.Message,
			Severity:    f.Severity,
			Remedy:      rem,
		})
		if f.ActionClass == "" {
			gr.Annotations = append(gr.Annotations, nil)
		} else {
			gr.Annotations = append(gr.Annotations, workflow.ViolationPolicy{ActionClass: f.ActionClass})
		}
	}

	runevidence.LabelStandalone(gr, decision)
	return gr, nil
}

// convertFindings copies the verification gate's internal-review
// findings onto the plugin-facing review.Finding slice, preserving the
// ActionClass classification so downstream KB-lookup and escalation
// routing (workflow.Provider partition,
// gate_runner.resolveKnowledgeBackedFindings) sees what the gate
// emitted rather than silently dropping it.
func convertFindings(findings []internalreview.Finding) []review.Finding {
	if len(findings) == 0 {
		return nil
	}
	out := make([]review.Finding, 0, len(findings))
	for _, f := range findings {
		out = append(out, review.Finding{
			Severity:    f.Severity,
			Category:    f.Category,
			Message:     f.Message,
			ActionClass: f.ActionClass,
			Remedy:      f.Remedy,
		})
	}
	return out
}

func verificationDiagnostic(e verifygate.Evaluation, decision runevidence.Decision, passed bool) string {
	switch {
	case passed:
		return ""
	case decision.Missing || decision.Contradicted:
		return "verification work evidence missing or contradicted"
	case len(e.Findings) > 0 && e.Findings[0].Category == "verification_policy_binding":
		return "verification policy binding failed"
	default:
		return e.RejectionDiagnostic()
	}
}

func evaluatedVerificationOutcome(evaluation verifygate.Evaluation) (string, string, bool) {
	disposition, summary, passed := verificationDisposition(evaluation)
	return disposition, summary + evaluation.ConsumerSummary, passed
}

func verificationDisposition(evaluation verifygate.Evaluation) (string, string, bool) {
	if evaluation.Blocked {
		return review.DispositionNeedsRevision, evaluation.BlockReason(), false
	}
	if evaluation.DegradedSummary != "" && allInfoSeverity(evaluation.Findings) {
		return review.DispositionApproved, evaluation.DegradedSummary, true
	}
	if evaluation.EnvironmentSummary != "" {
		return review.DispositionApproved, evaluation.EnvironmentSummary, true
	}
	if evaluation.Declared {
		return review.DispositionApproved, "Declared verification commands passed", true
	}
	return verificationOutcome(evaluation.Findings)
}

// verificationOutcome computes the gate-level outcome (disposition,
// summary, passed) from the build/test finding slice. The verification
// gate emits INFO findings for sandbox/network/environment failures
// (see plugins/weft-local/internal/gates/verification: classifyFailures
// + the timeout path) — those are advisory, not blocking. Anything more
// severe (LOW, MEDIUM, HIGH, CRITICAL) flips the gate to
// needs_revision / not-passed so the workflow engine routes the result
// into the revision loop (or escalation, per ActionClass).
//
// An earlier fix noted that the runner previously treated ANY non-empty
// findings slice as failed, so INFO-only env findings blocked workflow
// advance just as hard as CRITICAL real bugs. Routing both call sites
// (AsLocalGateFunc + RunLocal) through this helper makes the severity
// contract explicit and unit-testable.
func verificationOutcome(findings []internalreview.Finding) (disposition, summary string, passed bool) {
	if len(findings) == 0 {
		return review.DispositionApproved, "Build and tests passed", true
	}
	if allInfoSeverity(findings) {
		return review.DispositionApproved, "Build and tests passed (with INFO-only environment notes)", true
	}
	return review.DispositionNeedsRevision, "Build or tests failed", false
}

// allInfoSeverity reports whether every finding has severity INFO
// (case-insensitive, whitespace-trimmed) — i.e. nothing in the slice
// would block the gate. It is the exact complement of hasBlocking
// (acceptance_check_gate_runner.go) and delegates to it so the package
// has a single severity-aggregation loop over
// internalreview.IsBlockingSeverity. An empty slice is reported as `true`
// by convention; callers that care about the empty case check len() before
// calling this helper. Both predicate names stay exported-to-tests as the
// E1/E3 characterization anchors.
func allInfoSeverity(findings []internalreview.Finding) bool {
	return !hasBlocking(findings)
}

// Both local surfaces use this path; each gate owns its missing-evidence boundary.
func (r *VerificationGateRunner) check(ctx context.Context, data any) (verifygate.Evaluation, runevidence.Decision, error) {
	if execproc.HasProcessEvidenceCollector(ctx) && !execproc.HasProcessIdentityProbe(ctx) {
		ctx = execproc.WithProcessIdentityProbe(ctx, procidentity.ExecutionProbe{})
	}
	decision, err := runevidence.Evaluate(ctx, data)
	if err != nil {
		return verifygate.Evaluation{}, decision, err
	}
	if decision.Missing || decision.Contradicted {
		v := runevidence.MissingViolation(decision)
		return verifygate.Evaluation{Findings: []internalreview.Finding{{Category: v.Type, Message: v.Description, Severity: v.Severity, Recommendation: new(""), ActionClass: workflow.ActionAutoFix, Remedy: v.Remedy}}}, decision, nil
	}
	root := r.projectRoot
	if supplied, _, ok := extractGateInput(data); ok && supplied != "" {
		root = supplied
	}
	input := verifygate.VerificationInput{Root: root}
	if decision.Managed {
		input.ResultRef = &decision.Input.WorkspaceSnapshot.ResultRef
		input.CheckoutCommonDir = decision.Input.WorkspaceSnapshot.CheckoutCommonDir
		input.BaseCommit = input.ResultRef.BaseCommit
		input.PrepareCache = r.cache
	}
	evaluation, err := (&verifygate.BuildTestGate{}).Evaluate(ctx, input)
	var binding *verifygate.PolicyBindingError
	if ctx.Err() == nil && !errors.As(err, new(*execproc.ProcessObservationError)) && errors.As(err, &binding) {
		return verifygate.Evaluation{Blocked: true, Findings: []internalreview.Finding{{
			Category: "verification_policy_binding", Severity: "HIGH", Message: binding.Error(),
			ActionClass: workflow.ActionEscalate,
		}}}, decision, nil
	}
	for i := range evaluation.Findings {
		if evaluation.Findings[i].Remedy == nil || !evaluation.Findings[i].Remedy.Valid() {
			evaluation.Findings[i].Remedy = remedy.Agent(fmt.Sprintf("weft gate run verification --evidence %s", remedy.Quote(fmt.Sprintf(`{"root":%q}`, root))))
		}
	}
	return evaluation, decision, err
}
