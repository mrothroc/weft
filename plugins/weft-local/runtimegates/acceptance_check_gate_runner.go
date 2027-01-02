package runtimegates

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/core/executor"
	coreGate "wefthq.dev/weft/core/gate"
	coreresult "wefthq.dev/weft/core/result"
	"wefthq.dev/weft/internal/process"
	"wefthq.dev/weft/plugins/weft-local/internal/gatecache"
	"wefthq.dev/weft/plugins/weft-local/internal/gatecatalog"
	acceptancegate "wefthq.dev/weft/plugins/weft-local/internal/gates/acceptance"
	"wefthq.dev/weft/plugins/weft-local/internal/gates/remedy"
	"wefthq.dev/weft/plugins/weft-local/internal/gates/runevidence"
	verify "wefthq.dev/weft/plugins/weft-local/internal/gates/verification"
	internalreview "wefthq.dev/weft/plugins/weft-local/internal/review"
	criteria "wefthq.dev/weft/plugins/weft-local/internal/verification"
	"wefthq.dev/weft/plugins/weft-local/review"
	"wefthq.dev/weft/plugins/weft-local/workflow"
)

// AcceptanceCheckGateRunner runs the deterministic acceptance-check
// gate locally and, when opted in via workflow config, escalates to a
// stochastic LLM-based verifier for behavioral acceptance criteria the
// deterministic gate cannot evaluate. The deterministic gate stays the
// fast path: empty-diff and AC-names-files-not-in-diff cases are
// rejected without ever paying the LLM cost.
//
// See plugins/weft-local/internal/gates/acceptance for the gate
// implementation and the cost-guard heuristic.
type AcceptanceCheckGateRunner struct {
	// projectRoot is the fallback workspace root used when the gate
	// payload doesn't carry one. It mirrors VerificationGateRunner.
	projectRoot string
	cache       gatecache.Provider

	// stochasticVerifier is the optional LLM-based AC verifier. When
	// nil, the runner behaves deterministic only.
	stochasticVerifier acceptancegate.Verifier
	// stochasticEnabled is the workflow opt-in flag. The runner only
	// invokes the verifier when this is true AND a non-nil verifier was
	// configured. This double-gate keeps the deterministic-only default
	// even if a verifier instance is plumbed in.
	stochasticEnabled bool
}

// NewAcceptanceCheckGateRunner constructs a runner with the given
// project root as fallback. The stochastic verifier is unset by
// default (deterministic-only behavior). Use WithStochasticVerifier to
// enable the LLM escalation path.
func NewAcceptanceCheckGateRunner(projectRoot string) *AcceptanceCheckGateRunner {
	return &AcceptanceCheckGateRunner{projectRoot: projectRoot}
}

// WithManagedCache supplies the cache only after registry root admission.
func (r *AcceptanceCheckGateRunner) WithManagedCache(cache gatecache.Provider) *AcceptanceCheckGateRunner {
	r.cache = cache
	return r
}

func (r *AcceptanceCheckGateRunner) checkPlan(ctx context.Context, root string, d runevidence.Decision, p criteria.AcceptanceChecks, e acceptanceEvaluation) (acceptanceEvaluation, error) {
	if len(p.Unsupported) > 0 {
		e.unsupported = "not_applicable (unsupported command) " + strings.Join(p.Unsupported, ", ")
	}
	reject := func(message, action string) (acceptanceEvaluation, error) {
		e.behavior = message
		e.skipped = false
		e.verdict = "NEEDS_REVISION"
		e.findings = append(e.findings, review.Finding{Category: "acceptance_check", Severity: "HIGH", Message: message, ActionClass: action, Recommendation: new("")})
		return e, nil
	}
	if p.Invalid != "" {
		return reject(p.Invalid, workflow.ActionHumanDecision)
	}
	if len(p.Go)+len(p.Names) == 0 {
		return e, nil
	}
	var labels []string
	labels = append(labels, p.Names...)
	for _, c := range p.Go {
		labels = append(labels, c.Names...)
		if c.Filter != "" {
			labels = append(labels, c.Filter)
		}
		labels = append(labels, c.Packages...)
	}
	scope := fmt.Sprintf("%.1536s", strings.Join(labels, ", "))
	if e.skipped && !e.noNamedPaths {
		return reject(scope+" requires workspace inspection", workflow.ActionHumanDecision)
	}
	if r.projectRoot == "" || root != r.projectRoot {
		return reject("unapproved acceptance workspace", workflow.ActionHumanDecision)
	}
	input := verify.VerificationInput{Root: root}
	if d.Managed {
		if r.cache == nil {
			return reject("managed acceptance requires cache admission", workflow.ActionHumanDecision)
		}
		input.PrepareCache = r.cache
		input.ResultRef = &d.Input.WorkspaceSnapshot.ResultRef
		input.CheckoutCommonDir = d.Input.WorkspaceSnapshot.CheckoutCommonDir
	}
	summary, err := verify.RunAcceptanceGo(ctx, input, p)
	if err != nil {
		if ctx.Err() != nil || executor.ProcessObservationFailure(err) != nil || execproc.HasProcessEvidenceCollector(ctx) && executor.AttemptDrainFromContext(ctx) != nil && executor.AttemptDrainFromContext(ctx).Unknown() {
			return e, err
		}
		action := workflow.ActionAutoFix
		var env *verify.EnvironmentError
		if errors.As(err, &env) || errors.Is(err, context.DeadlineExceeded) {
			action = workflow.ActionHumanDecision
		}
		return reject(fmt.Sprintf("%.512s (%s)", strings.Join(strings.Fields(err.Error()), " "), scope), action)
	}
	e.behavior = summary + " for " + scope + "."
	if e.comparedPaths > 0 {
		e.behavior += " Named paths matched."
	}
	e.skipped = false
	e.verdict = "APPROVED"
	return e, nil
}

// WithStochasticVerifier returns the same runner with the stochastic
// verifier wired in and the opt-in flag enabled. Pass a nil verifier
// (or do not call this method) to keep the deterministic-only path.
//
// Wiring is performed at app initialization time after reading the
// resolved workflow definition's acceptance_check.stochastic stanza.
// See internal/app/app_services.go for the call site.
func (r *AcceptanceCheckGateRunner) WithStochasticVerifier(v acceptancegate.Verifier) *AcceptanceCheckGateRunner {
	if r == nil {
		return nil
	}
	r.stochasticVerifier = v
	r.stochasticEnabled = v != nil
	return r
}

const acceptanceCheckGateName = "acceptance_check"

// AsLocalGateFunc returns a LocalGateFunc handling the "acceptance_check"
// gate via the orchestrator pathway. Falls through for other gates.
//
// LocalGateFunc returns *coreresult.Result — the domain-neutral result
// envelope. The body builds a review.ReviewResult from the runChecks
// output ([]review.Finding) and lifts it into the neutral envelope via
// review.ToCoreResult so the rich Findings / Score / Disposition shape
// rides in Result.Details. No internal/gate types are referenced.
func (r *AcceptanceCheckGateRunner) AsLocalGateFunc() process.LocalGateFunc {
	return func(ctx context.Context, gateName string, artifact any) (*coreresult.Result, bool, error) {
		if gateName != acceptanceCheckGateName {
			return nil, false, nil
		}

		root, ac, taskID, taskTitle := extractAcceptanceContext(artifact, r.projectRoot)

		evaluation, decision, checkErr := r.checkEvidence(ctx, artifact, root, ac, taskID, taskTitle)
		if checkErr != nil {
			return nil, true, checkErr
		}
		if reason := evaluation.notApplicableReason(decision.Managed); reason != "" {
			emitTelemetry(taskID, evaluation.stochasticInvoked, evaluation.verdict, executor.GateEvaluationOutcomeNotApplicable, evaluation.latency)
			return &coreresult.Result{GateName: gateName, NotApplicable: true, Reason: reason}, true, nil
		}

		findings := evaluation.findings
		passed := !hasBlocking(findings)
		rr := review.ReviewResult{
			Source: acceptanceCheckGateName, Disposition: dispositionFromPassed(passed), Summary: evaluation.summary(passed),
		}
		if !decision.Managed {
			findings = append(findings, review.Finding{Category: "standalone_check_verdict", Severity: "INFO", Message: gatecatalog.StandaloneVerdictLabel, Recommendation: new("")})
		}
		for _, f := range findings {
			rr.Findings = append(rr.Findings, review.Finding{
				Severity:    f.Severity,
				Category:    f.Category,
				Message:     f.Message,
				ActionClass: f.ActionClass,
				Source:      f.Source,
				Remedy:      f.Remedy,
			})
		}
		emitTelemetry(taskID, evaluation.stochasticInvoked, evaluation.verdict, rr.Disposition, evaluation.latency)
		cr, err := review.ToCoreResult(rr, acceptanceCheckGateName)
		if err != nil {
			return nil, true, fmt.Errorf("encoding acceptance_check result: %w", err)
		}
		cr.EvaluationSkipped = passed && evaluation.skipped
		return &cr, true, nil
	}
}

// RunLocal runs the acceptance-check gate via the worker-mode local
// gate adapter. Implements workergates.LocalGateRunner.
func (r *AcceptanceCheckGateRunner) RunLocal(ctx context.Context, gateName string, output coreGate.StageOutput) (*coreGate.GateResult, error) {
	root, ac, taskID, taskTitle := extractAcceptanceContext(output.Data, r.projectRoot)

	evaluation, decision, checkErr := r.checkEvidence(ctx, output.Data, root, ac, taskID, taskTitle)
	if checkErr != nil {
		return nil, checkErr
	}
	if reason := evaluation.notApplicableReason(decision.Managed); reason != "" {
		emitTelemetry(taskID, evaluation.stochasticInvoked, evaluation.verdict, executor.GateEvaluationOutcomeNotApplicable, evaluation.latency)
		return &coreGate.GateResult{GateName: gateName, NotApplicable: true, Reason: reason}, nil
	}

	passed := !hasBlocking(evaluation.findings)
	gr := &coreGate.GateResult{
		GateName:          gateName,
		Passed:            passed,
		Reason:            evaluation.summary(passed),
		EvaluationSkipped: passed && evaluation.skipped,
		NoChangeValidated: passed && !evaluation.skipped && decision.Managed && decision.Unchanged && !decision.Dirty && decision.NoChange != nil,
	}
	for _, f := range evaluation.findings {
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
		if f.ActionClass != "" {
			gr.Annotations = append(gr.Annotations, workflow.ViolationPolicy{ActionClass: f.ActionClass})
		} else {
			gr.Annotations = append(gr.Annotations, nil)
		}
	}
	runevidence.LabelStandalone(gr, decision)
	emitTelemetry(taskID, evaluation.stochasticInvoked, evaluation.verdict, dispositionFromPassed(gr.Passed), evaluation.latency)
	return gr, nil
}

// runChecks composes the deterministic gate with the optional
// stochastic verifier. The deterministic gate runs first (cheap fast
// path); if it produces any blocking finding, we return immediately
// without invoking the verifier. The verifier is only consulted when
// (a) a verifier is configured AND opted-in, (b) the deterministic
// gate had a weak signal, AND (c) AC contains a behavioral phrase.
//
// Returns []review.Finding natively — the deterministic gate
// (acceptancegate.AcceptanceCheckGate.Check) and stochastic verifier
// (acceptancegate.Verifier.Verify) both produce []review.Finding
// directly, so no conversion happens here.
func (r *AcceptanceCheckGateRunner) runChecks(ctx context.Context, root, ac, taskID, taskTitle string, decision runevidence.Decision, plan criteria.AcceptanceChecks) (acceptanceEvaluation, error) {
	var ref *executor.WorkspaceResultRef
	if decision.Managed {
		ref = &decision.Input.WorkspaceSnapshot.ResultRef
	}
	g := &acceptancegate.AcceptanceCheckGate{}
	det, err := g.Evaluate(ctx, acceptancegate.AcceptanceInput{Root: root, AcceptanceCriteria: plan.Text, ResultRef: ref})
	if err != nil {
		if ref != nil || len(plan.Go)+len(plan.Names) > 0 || plan.Invalid != "" {
			return acceptanceEvaluation{}, err
		}
		// Same fail-open semantics as the deterministic gate uses for
		// inspect-failure: emit an INFO finding and return.
		//
		// ActionClass is HUMAN_DECISION, NOT AUTO_FIX, to stay
		// consistent with acceptance_check_gate.go's environment-error
		// branch (acceptance_check_gate.go ~:88). A gate-execution
		// error is an infrastructure/transport failure — the agent's
		// code is fine and cannot be rewritten to make the finding go
		// away, so AUTO_FIX would point the revision loop at the wrong
		// remediation. HUMAN_DECISION routes through gate_runner's
		// resolveKnowledgeBackedFindings path (operator-decides).
		return acceptanceEvaluation{skipped: true, verdict: "ERROR", findings: []review.Finding{{
			Severity:       "INFO",
			Category:       "environment",
			Message:        "acceptance_check: gate execution error: " + err.Error(),
			ActionClass:    "HUMAN_DECISION",
			Recommendation: new(""),
		}}}, nil
	}
	evaluation := acceptanceEvaluation{findings: det.Findings, skipped: det.Skipped, verdict: "APPROVED"}
	evaluation.comparedPaths = det.ComparedPaths
	evaluation.noNamedPaths = det.NoNamedPaths
	if det.NoNamedPaths {
		evaluation.skipped = true
		evaluation.verdict = "NOT_EVALUATED"
	}

	// If deterministic produced any blocking finding, stop here. The
	// stochastic verifier is an *escalation* of approval, not an
	// override of rejection.
	if hasBlocking(evaluation.findings) {
		evaluation.verdict = "NEEDS_REVISION"
		return evaluation, nil
	}

	if plan.Invalid != "" || len(plan.Go)+len(plan.Names)+len(plan.Unsupported) > 0 {
		return r.checkPlan(ctx, root, decision, plan, evaluation)
	}
	// Stochastic is opt-in. Bail out cleanly when disabled.
	if !r.stochasticEnabled || r.stochasticVerifier == nil {
		return evaluation, nil
	}

	// Decide whether to invoke the LLM. ShouldRunStochastic is the
	// cost guard: empty AC, empty diff, structural-only AC, or
	// strong-signal AC all skip the LLM.
	var touched []string
	var terr error
	if ref != nil {
		touched, terr = acceptancegate.CollectIntervalPaths(ctx, root, ref.BaseCommit, ref.HeadCommit)
	} else {
		touched, terr = acceptancegate.CollectTouchedPaths(ctx, root)
	}
	if terr != nil {
		if ref != nil {
			return evaluation, terr
		}
		// Fail open: if we cannot enumerate the diff we cannot build
		// a useful stochastic input. The deterministic gate already
		// approved; preserve that.
		return evaluation, nil
	}
	acPaths := acceptancegate.ExtractACFilePaths(ac)
	if !acceptancegate.ShouldRunStochastic(ac, acPaths, touched) {
		return evaluation, nil
	}

	var diffSummary string
	var summaryErr error
	if ref != nil {
		diffSummary, summaryErr = acceptancegate.BuildIntervalDiffSummary(ctx, root, ref.BaseCommit, ref.HeadCommit)
		if summaryErr != nil {
			return evaluation, summaryErr
		}
	} else {
		diffSummary, _ = acceptancegate.BuildDiffSummary(ctx, root)
	}

	evaluation.stochasticInvoked = true
	start := time.Now()
	llmFindings, _, verr := r.stochasticVerifier.Verify(ctx, acceptancegate.StochasticInput{
		Root:               root,
		AcceptanceCriteria: ac,
		DiffSummary:        diffSummary,
		TouchedPaths:       touched,
		TaskID:             taskID,
		TaskTitle:          taskTitle,
	})
	evaluation.latency = time.Since(start)
	if verr != nil {
		return evaluation, fmt.Errorf("acceptance_check: stochastic verifier: %w", verr)
	}

	evaluation.findings = append(evaluation.findings, llmFindings...)
	evaluation.skipped = false
	evaluation.verdict = "APPROVED"
	if hasBlocking(evaluation.findings) {
		evaluation.verdict = "NEEDS_REVISION"
	}
	return evaluation, nil
}

// hasBlocking reports whether the gate produced any finding that should
// block the transition. INFO-severity findings (e.g. "not a git repo —
// can't inspect diff") are non-blocking by design so the gate fails
// open in degraded environments rather than wedging the workflow.
//
// the R3 E3 design-section adjudication (PR #616): the prior exact-match INFO
// check was an implementation accident. Acceptance now uses the same
// normalized severity mechanics as internalreview.IsBlockingSeverity, so
// lowercase/padded INFO findings are non-blocking while empty severities
// still block fail-safe.
func hasBlocking(findings []review.Finding) bool {
	for _, f := range findings {
		if internalreview.IsBlockingSeverity(f.Severity) {
			return true
		}
	}
	return false
}

const noNamedPathsReason = "No file paths named in acceptance criteria; nothing checked by the path check. Workspace changes were confirmed."

func (e acceptanceEvaluation) notApplicableReason(managed bool) string {
	if e.unsupported != "" && e.skipped && !hasBlocking(e.findings) {
		reason := "AC not evaluated. " + e.unsupported
		if !managed {
			reason += " " + gatecatalog.StandaloneVerdictLabel
		}
		return reason
	}
	if !e.noNamedPaths || !e.skipped {
		return ""
	}
	const reason = "AC not evaluated. No eligible file paths were named and no behavioral check ran. Workspace changes were confirmed."
	if !managed {
		return reason + " " + gatecatalog.StandaloneVerdictLabel
	}
	return reason
}

func (e acceptanceEvaluation) summary(passed bool) string {
	if e.behavior != "" {
		return strings.TrimSpace(e.behavior + " " + e.unsupported)
	}
	if e.unsupported != "" {
		return "Named paths matched. " + e.unsupported
	}
	if e.noNamedPaths {
		return "Behavioral acceptance criteria were evaluated. " + noNamedPathsReason
	}
	if e.comparedPaths > 0 {
		if !passed {
			return fmt.Sprintf("Named paths/bare file names compared: %d. The workspace diff touched none of them by exact path or matching base name.", e.comparedPaths)
		}
		unit := "paths"
		if e.comparedPaths == 1 {
			unit = "path"
		}
		return fmt.Sprintf("Compared %d named %s with the workspace diff; at least one matched by exact path or bare base name.", e.comparedPaths, unit)
	}
	if passed {
		return "acceptance_check passed"
	}
	return "acceptance_check rejected: workspace does not show changes that satisfy the task acceptance criteria"
}

// dispositionFromPassed maps a coreGate Passed flag back to a textual
// disposition for the telemetry log line.
func dispositionFromPassed(passed bool) string {
	if passed {
		return review.DispositionApproved
	}
	return review.DispositionNeedsRevision
}

// extractAcceptanceContext is a thin wrapper around extractGateInput
// that also pulls TaskID/TaskTitle off WorkflowGateInput when present.
// Falls back to projectRoot when the artifact does not carry a Root.
func extractAcceptanceContext(artifact any, projectRoot string) (root, ac, taskID, taskTitle string) {
	root, ac, _ = extractGateInput(artifact)
	if root == "" {
		root = projectRoot
	}
	taskID, taskTitle = extractTaskIdentity(artifact)
	return root, ac, taskID, taskTitle
}

// emitTelemetry logs a structured slog entry capturing the per-task
// outcome of the acceptance-check gate. The shape is best-effort: when
// the stochastic verifier did not run, latency_ms is 0 and the verdict
// reflects the deterministic outcome. Token fields are placeholders
// for now (review-service does not yet plumb usage through the gate
// response — see the design doc's risk_assessment).
func emitTelemetry(taskID string, stochasticInvoked bool, verdict, disposition string, latency time.Duration) {
	slog.Info("acceptance_check gate completed",
		"gate", acceptanceCheckGateName,
		"task_id", taskID,
		"stochastic_invoked", stochasticInvoked,
		"verdict", verdict,
		"disposition", disposition,
		"latency_ms", latency.Milliseconds(),
		"prompt_tokens", 0,
		"completion_tokens", 0,
	)
}

type acceptanceEvaluation struct {
	behavior, unsupported string
	findings              []review.Finding
	comparedPaths         int
	noNamedPaths          bool
	skipped               bool
	stochasticInvoked     bool
	verdict               string
	latency               time.Duration
}

func (r *AcceptanceCheckGateRunner) checkEvidence(ctx context.Context, data any, root, ac, taskID, taskTitle string) (acceptanceEvaluation, runevidence.Decision, error) {
	decision, err := runevidence.Evaluate(ctx, data)
	if err != nil {
		return acceptanceEvaluation{}, decision, err
	}
	if decision.Missing || decision.Contradicted {
		v := runevidence.MissingViolation(decision)
		return acceptanceEvaluation{findings: []review.Finding{{Category: v.Type, Message: v.Description, Severity: v.Severity, Recommendation: new(""), ActionClass: workflow.ActionAutoFix, Remedy: v.Remedy}}, verdict: "NEEDS_REVISION"}, decision, nil
	}
	plan := criteria.ParseAcceptanceChecks(ac)
	if decision.Managed && decision.Unchanged {
		if len(plan.Go)+len(plan.Names)+len(plan.Unsupported) > 0 || plan.Invalid != "" {
			e, err := r.checkPlan(ctx, root, decision, plan, acceptanceEvaluation{skipped: true, verdict: "NOT_EVALUATED", noNamedPaths: true})
			return e, decision, err
		}
		return acceptanceEvaluation{findings: []review.Finding{{Category: "no_change_declared", Message: noChangeFindingMessage(decision.NoChange), Severity: "INFO", Recommendation: new("")}}, verdict: "APPROVED"}, decision, nil
	}
	evaluation, err := r.runChecks(ctx, root, ac, taskID, taskTitle, decision, plan)
	if err == nil && evaluation.noNamedPaths && evaluation.stochasticInvoked {
		evaluation.findings = append(evaluation.findings, review.Finding{
			Category: "acceptance_paths_not_evaluated", Severity: "INFO",
			Message: noNamedPathsReason, Recommendation: new(""),
		})
	}
	return evaluation, decision, err
}
