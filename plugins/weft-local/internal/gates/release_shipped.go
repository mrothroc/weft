package gates

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"time"
	"wefthq.dev/weft/core/plugin/transport"
	"wefthq.dev/weft/plugins/weft-local/internal/releasecode"

	"wefthq.dev/weft/core/gate"
	coreresult "wefthq.dev/weft/core/result"
	"wefthq.dev/weft/plugins/weft-local/internal/gates/remedy"
	"wefthq.dev/weft/plugins/weft-local/internal/gitstate"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	internalreview "wefthq.dev/weft/plugins/weft-local/internal/review"
	"wefthq.dev/weft/plugins/weft-local/internal/taskaudit"
	"wefthq.dev/weft/plugins/weft-local/workflow"
)

// ReleaseDeployInput is the evidence the ReleaseShippedGate consumes when
// the release-lifecycle workflow attempts to transition a release to deployed.
//
// The handler is responsible for collecting this evidence from storage and
// the local filesystem before invoking the gate. The gate is pure over its
// inputs aside from the git inspection it performs against the listed
// target roots.
type ReleaseDeployInput struct {
	// ReleaseID identifies the release being deployed (used in violation copy).
	ReleaseID string

	// TaskCount is the total number of tasks in the release.
	TaskCount int

	// CompletedTaskCount is the count whose status is "completed".
	CompletedTaskCount int

	CompletedDesignApprovals []CompletedTaskDesignApproval

	// IncompleteTaskTitles holds short descriptors of tasks that are not
	// completed yet. Capped by the caller; included verbatim in violation
	// descriptions.
	IncompleteTaskTitles []string

	// Resolution ties the release's target-repository label to exactly one
	// git root discovered from the operator's cwd. Its zero value refuses the
	// deploy, as does every status other than ResolutionResolved.
	Resolution Resolution

	// CodeReview captures the release-scoped code-review evidence the
	// release guardrail requires for the in_progress→deployed transition.
	// Empty zero value is interpreted as "no evidence" and is a hard
	// gate failure when CodeReview.Required is true (Q1/Q2 decisions).
	// See CodeReviewEvidence for the per-field contract.
	CodeReview CodeReviewEvidence

	// DependencyOrder captures the release-dependency evidence: Blocked is
	// true when a release this one depends on has not reached a success
	// terminal state of the release lifecycle, or when that could not be
	// verified (the evidence builder fails closed). Release ordering comes
	// only from explicit release dependencies; train: and phase: labels
	// block nothing. The storage lookups live in the evidence builder
	// (taskpolicy.EvaluateReleaseDependencies), keeping this gate pure over
	// its DTO.
	DependencyOrder ReleaseDependencyEvidence
}

type CompletedTaskDesignApproval struct {
	TaskID    string
	Source    string
	ReceiptID string
}

// ReleaseDependencyEvidence mirrors taskpolicy.ReleaseDependencyEvidence at
// the gate seam so the gate package does not depend on taskpolicy. See
// plugins/weft-local/internal/taskpolicy/release_dependencies.go for
// semantics.
type ReleaseDependencyEvidence struct {
	Blocked bool
	Reason  string
	// ArchivedBlockers names each depended-on release that satisfied its
	// dependency by a success terminal other than deployed.
	ArchivedBlockers []string
}

// CodeReviewEvidence describes the release-scoped code-review subcheck
// input. The handler is responsible for populating every field from
// storage before invoking the gate.
//
// Field semantics:
//   - Required: true when the deploy-target release expects a code
//     review (the default; the field exists so legacy callers can
//     opt out explicitly without re-shaping the input). When false, the
//     subcheck short-circuits to "pass" and does not consume the other
//     fields.
//   - ReleaseSourceSHA: the canonical fingerprint of the release's
//     current code state. Empty means "release does not yet track a
//     source_sha" (e.g. older releases predating the SHA-alignment
//     feature); the staleness check then short-circuits to
//     "no comparison possible" and does not emit a WARNING.
//   - LatestVerdict: the verdict of the most-recent release-scoped
//     code review. Empty string means "no review found" and is a hard
//     gate failure unless AllowSkipFlag is true. The check accepts
//     "approved" and a validated "needs_revision" with audited deferrals.
//   - LatestSourceSHA: the source_sha the most-recent review actually
//     analyzed. Compared against ReleaseSourceSHA when both are present;
//     a mismatch emits a non-blocking WARNING (Q4).
//   - LatestReviewedAt: the timestamp of the latest review (informational;
//     surfaced in violation descriptions).
//   - AllowSkipFlag: true when the operator passed
//     --allow-skip-code-review (Q1). Bypasses the
//     missing-evidence and non-approved-verdict failures but emits a
//     `code_review_bypass` advisory violation so the deploy isn't
//     silent. The handler is also responsible for writing an audit-log
//     entry (operator identity + timestamp + release_id) when this is
//     set; the gate trusts the caller to have done so.
//   - AllowSkipOperator and AllowSkipReason populate the advisory's
//     description so reviewers see WHO and WHY in the gate output.
type CodeReviewEvidence struct {
	ActiveProvider transport.PluginIdentity
	// ActiveProviderComponent is the active review:code provider's component
	// id. Version 2 rows stamp the owner component and the deploy gate compares
	// it; the version 1 path does not use it.
	ActiveProviderComponent string
	ProviderError           string
	ProjectID               string
	LatestEvidenceJSON      string
	DeployRoot              string
	DeployCommit            string
	ReadError               string
	Required                bool
	ReleaseSourceSHA        string
	LatestVerdict           string
	LatestReviewID          string
	LatestFindingsJSON      string
	DeferralOperator        string
	Deferrals               []releasecode.Deferral
	DeferralTasks           map[string]DeferralTaskEvidence
	LatestSourceSHA         string
	LatestReviewedAt        time.Time
	AllowSkipFlag           bool
	AllowSkipOperator       string
	AllowSkipReason         string

	// Version 2 (per-reviewer) fields. When the release has ANY
	// release_review_attempts row the handler sets HasAttempts and
	// populates these; the version 1 path is then never consulted. A
	// failed attempts read sets AttemptsReadError and the gate refuses
	// (it never falls back to version 1). AttemptResults carries the
	// linked review_results row per attempt result id so the gate stays
	// pure over its DTO.
	HasAttempts       bool
	AttemptsReadError string
	Attempts          []model.ReleaseReviewAttempt
	AttemptResults    map[string]*model.ReviewResult
	Claimants         []string
}

// ReleaseShippedGate verifies that a release is actually shipped:
// every task is completed, every worktree referenced by tasks is clean,
// every branch is pushed up to its upstream.
//
// This gate exists because "deployed" is an operator promise that today is
// asserted by clicking through `releases action=update status=deployed`.
// Before this gate, the promise was unverified — task workflows could mark
// tasks complete without commits ever landing, and the release transition
// would still succeed. The gate makes the deploy transition refuse to flip
// status until the worktree state matches the promise.
type ReleaseShippedGate struct{}

// NewReleaseShippedGate constructs the gate with no configurable knobs.
func NewReleaseShippedGate() *ReleaseShippedGate { return &ReleaseShippedGate{} }

func (g *ReleaseShippedGate) Name() string        { return "ReleaseShippedGate" }
func (g *ReleaseShippedGate) Type() gate.GateType { return gate.Deterministic }

// Check inspects StageOutput.Data — which must be ReleaseDeployInput — and
// returns violations for each unmet condition. A failure to extract the
// input shape is returned as a non-nil error (gate-level failure), not a
// violation, because that indicates wiring rot rather than artifact state.
func (g *ReleaseShippedGate) Check(ctx context.Context, output gate.StageOutput) (gate.GateResult, error) {
	input, ok := output.Data.(ReleaseDeployInput)
	if !ok {
		return gate.GateResult{}, fmt.Errorf("ReleaseShippedGate: expected ReleaseDeployInput, got %T", output.Data)
	}

	res := gate.GateResult{GateName: g.Name()}

	// 1. Every task must be completed.
	if input.CompletedTaskCount < input.TaskCount {
		incomplete := input.TaskCount - input.CompletedTaskCount
		desc := fmt.Sprintf(
			"release %s has %d task(s) not yet completed (out of %d)",
			input.ReleaseID, incomplete, input.TaskCount,
		)
		if len(input.IncompleteTaskTitles) > 0 {
			desc += ": "
			for i, title := range input.IncompleteTaskTitles {
				if i > 0 {
					desc += ", "
				}
				desc += fmt.Sprintf("%q", title)
			}
		}
		res.Violations = append(res.Violations, gate.Violation{
			Type:        "completeness",
			Description: desc,
			Severity:    "critical",
			Remedy: remedy.Agent(fmt.Sprintf("weft tasks list --project-id %s --release-id %s",
				valueOrString(input.CodeReview.ProjectID, "<project-id>"), input.ReleaseID)),
		})
		res.Annotations = append(res.Annotations, workflow.ViolationPolicy{ActionClass: workflow.ActionHumanDecision})
	}

	// 2. The target repository must resolve to exactly one worktree, which
	// must then be clean and pushed.
	if input.Resolution.Status != ResolutionResolved || len(input.Resolution.Roots) != 1 {
		res.Violations = append(res.Violations, targetResolutionViolation(input.ReleaseID, input.Resolution))
		res.Annotations = append(res.Annotations, workflow.ViolationPolicy{ActionClass: workflow.ActionHumanDecision})
	}
	for _, root := range resolvedRoots(input.Resolution) {
		st, err := gitstate.Inspect(ctx, root)
		if err != nil {
			res.Violations = append(res.Violations, gate.Violation{
				Type:        "operability",
				Description: fmt.Sprintf("worktree %s could not be inspected: %v", root, err),
				Severity:    "critical",
				Remedy:      remedy.Agent(fmt.Sprintf("git -C %s status --short", remedy.Quote(root))),
			})
			res.Annotations = append(res.Annotations, workflow.ViolationPolicy{ActionClass: workflow.ActionHumanDecision})
			continue
		}
		if !st.IsClean() {
			res.Violations = append(res.Violations, gate.Violation{
				Type: "git_state",
				Description: fmt.Sprintf(
					"worktree %s has %d uncommitted file(s) on branch %s; commit and push before deploying",
					root, st.UncommittedFiles, displayBranch(st.Branch),
				),
				Severity: "critical",
				Remedy:   remedy.Agent(fmt.Sprintf("git -C %s status --short", remedy.Quote(root))),
			})
			res.Annotations = append(res.Annotations, workflow.ViolationPolicy{ActionClass: workflow.ActionHumanDecision})
			// Don't double-report ahead/behind on a dirty tree — fix the dirt first.
			continue
		}
		if !st.IsPushed() {
			switch {
			case st.Upstream == "":
				res.Violations = append(res.Violations, gate.Violation{
					Type: "git_state",
					Description: fmt.Sprintf(
						"worktree %s has no upstream tracking branch configured; "+
							"set up `git push -u <remote> %s` before deploying",
						root, displayBranch(st.Branch),
					),
					Severity: "high",
					Remedy:   remedy.Agent(fmt.Sprintf("git -C %s push -u origin %s", remedy.Quote(root), remedy.Quote(displayBranch(st.Branch)))),
				})
				res.Annotations = append(res.Annotations, workflow.ViolationPolicy{ActionClass: workflow.ActionHumanDecision})
			case st.Ahead > 0 && st.Behind == 0:
				res.Violations = append(res.Violations, gate.Violation{
					Type: "git_state",
					Description: fmt.Sprintf(
						"worktree %s has %d unpushed commit(s) on %s vs %s; push before deploying",
						root, st.Ahead, displayBranch(st.Branch), st.Upstream,
					),
					Severity: "critical",
					Remedy:   remedy.Agent(fmt.Sprintf("git -C %s push", remedy.Quote(root))),
				})
				res.Annotations = append(res.Annotations, workflow.ViolationPolicy{ActionClass: workflow.ActionHumanDecision})
			case st.Behind > 0 && st.Ahead == 0:
				res.Violations = append(res.Violations, gate.Violation{
					Type: "git_state",
					Description: fmt.Sprintf(
						"worktree %s is %d commit(s) behind %s; integrate upstream before deploying",
						root, st.Behind, st.Upstream,
					),
					Severity: "high",
					Remedy:   remedy.Agent(fmt.Sprintf("git -C %s pull --ff-only", remedy.Quote(root))),
				})
				res.Annotations = append(res.Annotations, workflow.ViolationPolicy{ActionClass: workflow.ActionHumanDecision})
			default:
				res.Violations = append(res.Violations, gate.Violation{
					Type: "git_state",
					Description: fmt.Sprintf(
						"worktree %s has diverged from %s (%d ahead, %d behind); reconcile before deploying",
						root, st.Upstream, st.Ahead, st.Behind,
					),
					Severity: "critical",
					Remedy:   remedy.Agent(fmt.Sprintf("git -C %s status -sb", remedy.Quote(root))),
				})
				res.Annotations = append(res.Annotations, workflow.ViolationPolicy{ActionClass: workflow.ActionHumanDecision})
			}
		}
	}

	// 3. Release-scoped code-review evidence subcheck.
	// See CodeReviewEvidence doc for the field-by-field contract. The
	// blocking-vs-advisory distinction is encoded in Severity, then
	// res.Passed is computed by counting only blocking severities so
	// stale-SHA WARNINGs and bypass advisories don't fail the gate.
	reviewViolations, deferrals, decision := runCodeReviewEvidenceChecks(ctx, input)
	for i, v := range reviewViolations {
		res.Violations = append(res.Violations, v)
		if i < len(deferrals) {
			res.Annotations = append(res.Annotations, deferrals[i])
		} else {
			res.Annotations = append(res.Annotations, workflow.ViolationPolicy{ActionClass: workflow.ActionHumanDecision})
		}
	}
	// The accepted version 2 decision rides as an info advisory with its
	// annotation so the RunResult annotation slice stays aligned-by-index with
	// the violations (Merge drops a mismatched pair). The advisory is
	// non-blocking; it only makes the decision visible in the deploy record.
	if decision != nil {
		res.Violations = append(res.Violations, gate.Violation{
			Type:        "code_review_decision",
			Severity:    "info",
			Description: fmt.Sprintf("release %s recorded a release review decision (%s)", input.ReleaseID, decision.Outcome),
			Remedy:      remedy.Agent(fmt.Sprintf("weft releases get --release-id %s", input.ReleaseID)),
		})
		res.Annotations = append(res.Annotations, *decision)
	}

	// 4. Release-dependency subcheck. A release cannot deploy while a release
	// it depends on has not shipped. The storage-backed evaluation happens in
	// the evidence builder; the gate only inspects the plain evidence here so
	// it stays pure over its DTO.
	for _, v := range runReleaseDependencyCheck(input) {
		res.Violations = append(res.Violations, v)
		res.Annotations = append(res.Annotations, workflow.ViolationPolicy{ActionClass: workflow.ActionHumanDecision})
	}

	for _, approval := range input.CompletedDesignApprovals {
		var advisory gate.Violation
		switch approval.Source {
		case model.DesignApprovalOperatorOverride:
			advisory = gate.Violation{Type: "design_operator_override", Severity: "warning",
				Description: fmt.Sprintf("task %s completed under audited design operator override %s", approval.TaskID, approval.ReceiptID),
				Remedy:      remedy.Agent(fmt.Sprintf("weft tasks get --task-id %s", approval.TaskID))}
		case taskaudit.DesignApprovalLegacyUnverified:
			advisory = gate.Violation{Type: "design_approval_unverified", Severity: "warning",
				Description: fmt.Sprintf("task %s has historical completion without verified design approval evidence", approval.TaskID),
				Remedy:      remedy.Agent(fmt.Sprintf("weft designs review --task-id %s", approval.TaskID))}
		default:
			continue
		}
		res.Violations = append(res.Violations, advisory)
		res.Annotations = append(res.Annotations, workflow.ViolationPolicy{ActionClass: workflow.ActionHumanDecision})
	}
	res.Passed = !hasBlockingViolation(res.Violations)
	return res, nil
}

func resolvedRoots(resolution Resolution) []string {
	if resolution.Status != ResolutionResolved || len(resolution.Roots) != 1 {
		return nil
	}
	return resolution.Roots
}

func targetResolutionViolation(releaseID string, resolution Resolution) gate.Violation {
	invocation := fmt.Sprintf("`weft releases update --release-id %s --status deployed`", releaseID)
	command := fmt.Sprintf("weft releases update --release-id %s --status deployed", releaseID)
	return gate.Violation{
		Type:        "operability",
		Description: TargetResolutionRefusal(releaseID, invocation, "operator cwd", resolution),
		Severity:    "critical",
		Remedy:      remedy.Agent(command),
	}
}

// runReleaseDependencyCheck emits a single critical `release_dependencies`
// violation when the dependency evidence says the deploy is blocked. When a
// dependency was satisfied by a non-deployed success terminal (an archived
// release), it emits one non-blocking INFO
// `release_dependencies_archived_blocker` naming each such release, so the
// pass is visible in the deploy record.
func runReleaseDependencyCheck(input ReleaseDeployInput) []gate.Violation {
	var out []gate.Violation
	if input.DependencyOrder.Blocked {
		out = append(out, gate.Violation{
			Type:        "release_dependencies",
			Severity:    "critical",
			Description: input.DependencyOrder.Reason,
			Remedy:      remedy.Agent(fmt.Sprintf("weft releases get --release-id %s", input.ReleaseID)),
		})
	}
	if len(input.DependencyOrder.ArchivedBlockers) > 0 {
		out = append(out, gate.Violation{
			Type:     "release_dependencies_archived_blocker",
			Severity: "info",
			Description: fmt.Sprintf(
				"release %s: dependency satisfied by archived release(s) that may not have deployed: %s",
				input.ReleaseID, strings.Join(input.DependencyOrder.ArchivedBlockers, "; ")),
			Remedy: remedy.Agent(fmt.Sprintf("weft releases get --release-id %s", input.ReleaseID)),
		})
	}
	return out
}

// runCodeReviewEvidenceCheck returns deferral drafts aligned with the leading
// INFO advisories when the review subcheck accepts a complete deferral set.
func runCodeReviewEvidenceCheck(input ReleaseDeployInput) ([]gate.Violation, []releasecode.DeferralAuditDraft) {
	violations, drafts := runCodeReviewEvidenceCheckRaw(input)
	ensureCodeReviewRemedies(input, violations)
	return violations, drafts
}

func runCodeReviewEvidenceCheckRaw(input ReleaseDeployInput) ([]gate.Violation, []releasecode.DeferralAuditDraft) {
	ev := input.CodeReview
	if !ev.Required {
		return nil, nil
	}
	if ev.AllowSkipFlag && len(ev.Deferrals) != 0 {
		return []gate.Violation{codeReviewRefusal("submit audited deferrals without the code-review skip flag")}, nil
	}
	if ev.AllowSkipFlag {
		who := ev.AllowSkipOperator
		if who == "" {
			who = "(operator unknown)"
		}
		why := ev.AllowSkipReason
		if why == "" {
			why = "(no reason supplied)"
		}
		return []gate.Violation{{
			Type:     "code_review_bypass",
			Severity: "info",
			Description: fmt.Sprintf(
				"release %s deployed without release-scoped code review via --allow-skip-code-review (operator=%s, reason=%s); audit-log entry required",
				input.ReleaseID, who, why,
			),
			Remedy: codeReviewBypassRemedy(input, who, why),
		}}, nil
	}

	if ev.ReadError != "" {
		return []gate.Violation{codeReviewRefusal(fmt.Sprintf("could not read latest release-scoped code review: %s. %s", ev.ReadError, codeReviewRerun(input, releasecode.Evidence{})))}, nil
	}
	e, err := releasecode.Decode(ev.LatestEvidenceJSON)
	switch ev.LatestVerdict {
	case "":
		return []gate.Violation{codeReviewRefusal(fmt.Sprintf("release %s has no release-scoped code review on file; %s", input.ReleaseID, codeReviewRerun(input, releasecode.Evidence{})))}, nil
	case "approved", "needs_revision":
	default:
		return []gate.Violation{codeReviewRefusal(fmt.Sprintf("release %s latest code review verdict is %q; obtain a complete approved review or resolve eligible findings through audited deferrals. %s", input.ReleaseID, ev.LatestVerdict, codeReviewRerun(input, e)))}, nil
	}
	if err == nil {
		err = e.Validate(ev.ProjectID, input.ReleaseID)
	}
	if err == nil && (ev.DeployCommit == "" || e.Commit != ev.DeployCommit || e.Root != filepath.Clean(ev.DeployRoot)) {
		err = fmt.Errorf("review commit/root mismatch")
	}
	if err == nil {
		switch {
		case ev.ProviderError != "":
			err = errors.New(ev.ProviderError)
		case ev.ActiveProvider.PluginID == "" || ev.ActiveProvider.DiscoverySource == "":
			err = errors.New("host runtime context did not supply an active review:code provider")
		case e.ID != ev.ActiveProvider.PluginID || e.Source != ev.ActiveProvider.DiscoverySource:
			err = fmt.Errorf("review provider %q (%s) is not the active review:code provider %q (%s)", e.ID, e.Source, ev.ActiveProvider.PluginID, ev.ActiveProvider.DiscoverySource)
		}
	}
	var out []gate.Violation
	var drafts []releasecode.DeferralAuditDraft
	switch {
	case err != nil:
		out = append(out, codeReviewRefusal(fmt.Sprintf("invalid release-scoped code review evidence for verdict %q: %v. %s", ev.LatestVerdict, err, codeReviewRerun(input, e))))
		if ev.LatestVerdict != "approved" {
			return out, nil
		}
	case ev.LatestVerdict == "needs_revision":
		out, drafts = checkCodeReviewDeferrals(input, e)
		if len(drafts) == 0 {
			return out, nil
		}
	case len(ev.Deferrals) > 0:
		return []gate.Violation{codeReviewRefusal("the latest review is approved; omit --code-review-deferrals and use the normal deploy command")}, nil
	}

	return appendSourceAdvisory(out, input, ev), drafts
}
func appendSourceAdvisory(out []gate.Violation, input ReleaseDeployInput, ev CodeReviewEvidence) []gate.Violation {
	// Q4 staleness: compare fingerprints on an approval or an accepted deferral set.
	//
	// Description includes a rollout-window operator hint: during the
	// SHA-alignment rollout window operators saw the bare staleness message
	// and had no steer toward the "this is the rollout, not real drift"
	// interpretation. The hint mirrors the phrasing established by
	// internal/cli/source_sha.go:writeSourceSHAWarning and the gate runner's
	// ErrCloudReviewPipelineBehindExpectedVersion so search-ability
	// across runbooks, warnings, and operator docs stays unified.
	if ev.ReleaseSourceSHA != "" && ev.LatestSourceSHA != "" && ev.ReleaseSourceSHA != ev.LatestSourceSHA {
		out = append(out, gate.Violation{
			Type:     "code_review_stale",
			Severity: "WARNING",
			Description: fmt.Sprintf(
				"Latest review source_sha (%s) does not match current release source_sha (%s); review may be stale — consider re-reviewing before deploying. "+
					"If you are inside the SHA-alignment rollout window the review pipeline may be behind expected version: "+
					"rebuild and reinstall the relevant plugin (e.g. `weft plugin install <path>`) to pick up the new SHA shape, then fully restart Claude/your MCP client and re-run the review before deploying.",
				ev.LatestSourceSHA, ev.ReleaseSourceSHA,
			),
			Remedy: codeReviewRerunRemedy(input),
		})
	}
	return out
}

// hasBlockingViolation returns true if at least one violation has a
// severity that should block the transition. "WARNING" and "info"
// are explicitly non-blocking — they exist to surface staleness and
// bypass-acknowledgment signals without false-failing the gate.
//
// the R3 E3 design-section adjudication (PR #616): the prior four-literal
// case-sensitive allow-list was an accident of in-package emission casing.
// The policy remains deliberately distinct from IsBlockingSeverity:
// WARNING and INFO are advisory in release_shipped (Q4), but mechanics
// normalize casing/whitespace via NormalizeSeverity.
func hasBlockingViolation(violations []gate.Violation) bool {
	for _, v := range violations {
		switch internalreview.NormalizeSeverity(v.Severity) {
		case "WARNING", "INFO":
			continue
		}
		return true
	}
	return false
}

// suppress unused-import warning when CodeReviewEvidence is built
// without populating LatestReviewedAt (the field is informational
// today and only consumed in violation descriptions when surfaced
// by the handler).
var _ time.Time

func displayBranch(b string) string {
	if b == "" {
		return "(detached HEAD)"
	}
	return b
}

// Compile-time interface check.
var _ gate.Gate = (*ReleaseShippedGate)(nil)

func codeReviewRerun(input ReleaseDeployInput, e releasecode.Evidence) string {
	reviewed := e.Commit
	if reviewed == "" {
		reviewed = "missing"
	}
	deploy := input.CodeReview.DeployCommit
	if deploy == "" {
		deploy = "<deploy-sha>"
	}
	roster := "<complete-related-files-json>"
	guidance := "<release-review-guidance>"
	if len(e.Declared) > 0 {
		b, err := json.Marshal(e.Declared)
		if err == nil {
			roster = string(b)
		}
	}
	if e.Guidance != "" {
		guidance = e.Guidance
	}
	root := input.CodeReview.DeployRoot
	if root == "" {
		root = "<absolute-deploy-root>"
	}
	project := input.CodeReview.ProjectID
	if project == "" {
		project = "<project-id>"
	}
	release := input.ReleaseID
	if release == "" {
		release = "<release-id>"
	}
	quote := func(s string) string { return "'" + strings.ReplaceAll(s, "'", "'\"'\"'") + "'" }
	return fmt.Sprintf("Code review does not certify deploy commit %s (reviewed %s). At that commit, re-run: weft code review --project-id %s --release-id %s --code-files %s --root %s --guidance %s. Include the complete related file set in one review.", deploy, reviewed, project, release, quote(roster), quote(root), quote(guidance))
}

func codeReviewBypassRemedy(input ReleaseDeployInput, operator, reason string) *coreresult.Remedy {
	if operator == "" {
		operator = "<operator>"
	}
	if reason == "" {
		reason = "<why the review is bypassed>"
	}
	return remedy.Operator(fmt.Sprintf(
		"weft releases update --release-id %s --status deployed --allow-skip-code-review --operator %s --bypass-reason %s",
		input.ReleaseID, remedy.Quote(operator), remedy.Quote(reason),
	))
}

func codeReviewRerunRemedy(input ReleaseDeployInput) *coreresult.Remedy {
	ev := input.CodeReview
	project := valueOrString(ev.ProjectID, "<project-id>")
	release := valueOrString(input.ReleaseID, "<release-id>")
	root := valueOrString(ev.DeployRoot, "<absolute-deploy-root>")
	guidance := "<release-review-guidance>"
	return remedy.Agent(fmt.Sprintf(
		"weft code review --project-id %s --release-id %s --base-ref <base-ref> --root %s --code-files %s --guidance %s",
		project, release, remedy.Quote(root), remedy.Quote("<complete-related-files-json>"), remedy.Quote(guidance),
	))
}

func valueOrString(value, fallback string) string {
	if value == "" {
		return fallback
	}
	return value
}

func ensureCodeReviewRemedies(input ReleaseDeployInput, violations []gate.Violation) {
	for i := range violations {
		if violations[i].Remedy != nil && violations[i].Remedy.Valid() {
			continue
		}
		switch violations[i].Type {
		case "code_review_bypass":
			violations[i].Remedy = codeReviewBypassRemedy(input, input.CodeReview.AllowSkipOperator, input.CodeReview.AllowSkipReason)
		case "code_review_deferral":
			violations[i].Remedy = remedy.Operator(fmt.Sprintf(
				"weft releases update --release-id %s --status deployed --operator %s",
				input.ReleaseID, remedy.Quote(valueOrString(input.CodeReview.DeferralOperator, "<operator>")),
			))
		default:
			violations[i].Remedy = codeReviewRerunRemedy(input)
		}
	}
}
