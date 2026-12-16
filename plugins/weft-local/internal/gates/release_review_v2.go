package gates

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"wefthq.dev/weft/core/gate"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/releasecode"
	"wefthq.dev/weft/plugins/weft-local/internal/review"
	"wefthq.dev/weft/plugins/weft-local/internal/reviewchain"
	"wefthq.dev/weft/plugins/weft-local/reviewer"
)

// This file implements the version 2 (per-reviewer) deploy policy. It is
// selected whenever the release has ANY release_review_attempts row; the
// version 1 path is never a fallback (see runCodeReviewEvidenceChecks). The
// gate reconstructs the policy at the deploy commit, verifies every required
// reviewer slot independently, and returns exactly one decision draft on a
// pass. The writer commits that row in the same transaction as the release
// status change.

// The accepted version 2 decision the gate returns as an annotation is
// releasecode.ReleaseReviewDecisionDraft: one shared type so the gate and the
// storage writer cannot diverge. The persisted row
// (releasecode.ReleaseReviewDecision) is stamped and written by the release
// transaction.

// v2Row is one validated reviewer row plus its canonical request.
type v2Row struct {
	slot        string
	attempt     model.ReleaseReviewAttempt
	result      *model.ReviewResult
	evidence    releasecode.EvidenceV2
	request     reviewer.Request
	findings    []v2Finding
	disposition string
}

// v2Finding is one stored finding with its reviewer-specific reference.
type v2Finding struct {
	releasecode.EvidenceFinding
	ref string
}

// runCodeReviewEvidenceChecks dispatches between the version 1 and version 2
// policy. A release with any attempt row is never judged on the version 1
// path: a missing or unreadable read refuses.
func runCodeReviewEvidenceChecks(ctx context.Context, input ReleaseDeployInput) ([]gate.Violation, []releasecode.DeferralAuditDraft, *releasecode.ReleaseReviewDecisionDraft) {
	ev := input.CodeReview
	if !ev.Required {
		return nil, nil, nil
	}
	if ev.AttemptsReadError != "" {
		return []gate.Violation{codeReviewRefusal(fmt.Sprintf(
			"release %s: could not read per-reviewer release review attempts: %s; the deploy gate refuses rather than falling back to the version 1 evidence path",
			input.ReleaseID, ev.AttemptsReadError))}, nil, nil
	}
	if !ev.HasAttempts {
		if !ev.AllowSkipFlag && ev.ReadError == "" && ev.LatestVerdict != "" {
			return []gate.Violation{codeReviewRefusal(fmt.Sprintf("release %s: release_review_required: version 1 evidence (%s) is historical; re-run the release review with weft code review --release-id %s --base-ref <base> at the deploy commit", input.ReleaseID, ev.LatestVerdict, input.ReleaseID))}, nil, nil
		}
		violations, drafts := runCodeReviewEvidenceCheck(input)
		return violations, drafts, nil
	}
	return runReleaseReviewV2Check(ctx, input)
}

func runReleaseReviewV2Check(ctx context.Context, input ReleaseDeployInput) ([]gate.Violation, []releasecode.DeferralAuditDraft, *releasecode.ReleaseReviewDecisionDraft) {
	ev := input.CodeReview
	if ev.AllowSkipFlag {
		return v2BypassDecision(input)
	}
	if ev.ProviderError != "" {
		return []gate.Violation{codeReviewRefusal(fmt.Sprintf("invalid release-scoped code review evidence: %s", ev.ProviderError))}, nil, nil
	}
	if ev.DeployRoot == "" || ev.DeployCommit == "" {
		return []gate.Violation{codeReviewRefusal(fmt.Sprintf(
			"release %s: the deploy commit and root are required to evaluate the per-reviewer policy; deploy from the resolved target checkout", input.ReleaseID))}, nil, nil
	}
	if ev.ActiveProvider.PluginID == "" || ev.ActiveProvider.DiscoverySource == "" {
		return []gate.Violation{codeReviewRefusal("host runtime context did not supply an active review:code provider")}, nil, nil
	}
	policy, err := reviewchain.LoadPolicy(ctx, ev.DeployRoot, ev.DeployCommit)
	if err != nil {
		return []gate.Violation{codeReviewRefusal(fmt.Sprintf("release %s: could not load the review policy at the deploy commit: %v", input.ReleaseID, err))}, nil, nil
	}
	policyDigest, err := policy.Digest()
	if err != nil {
		return []gate.Violation{codeReviewRefusal(fmt.Sprintf("release %s: the review policy at the deploy commit is invalid: %v", input.ReleaseID, err))}, nil, nil
	}

	bySlot := make(map[string]model.ReleaseReviewAttempt, len(ev.Attempts))
	for _, attempt := range ev.Attempts {
		bySlot[attempt.Slot] = attempt
	}
	required := make(map[string]bool, len(policy.Required))
	for _, slot := range policy.Required {
		required[slot] = true
	}
	claimants := make(map[string]bool, len(ev.Claimants))
	for _, c := range ev.Claimants {
		claimants[strings.ToLower(strings.TrimSpace(c))] = true
	}

	var violations []gate.Violation
	var rows []v2Row
	selected := make([]string, 0, len(policy.Required))

	// A row is required by the policy's stable slot id. A missing required
	// slot refuses; an optional slot with no attempt is silent. Every present
	// row is validated and its findings inspected (including optional rows).
	for _, spec := range policy.Reviewers {
		attempt, present := bySlot[spec.ID]
		if !present {
			if required[spec.ID] {
				violations = append(violations, codeReviewRefusal(fmt.Sprintf(
					"release %s: required reviewer %q has no per-reviewer attempt row; run the %s review at deploy commit %s",
					input.ReleaseID, spec.ID, spec.ID, shortSHA(ev.DeployCommit))))
			}
			continue
		}
		row, err := validateV2Row(input, policy, policyDigest, attempt)
		if err != nil {
			violations = append(violations, codeReviewRefusal(fmt.Sprintf(
				"release %s: reviewer %q evidence is not a finalized, in-scope version 2 verdict: %v",
				input.ReleaseID, spec.ID, err)))
			continue
		}
		rows = append(rows, row)
		if required[spec.ID] {
			selected = append(selected, row.result.ID)
		}
	}
	if len(violations) != 0 {
		return violations, nil, nil
	}

	// Canonical scope: the first static row defines base and roster; every
	// other row must agree with it on the reviewed scope.
	var canonical *v2Row
	for i := range rows {
		if rows[i].request.Reviewer.TrustKind == "deterministic" {
			canonical = &rows[i]
			break
		}
	}
	if canonical == nil {
		return []gate.Violation{codeReviewRefusal(fmt.Sprintf(
			"release %s: the per-reviewer policy has no deterministic static row to anchor the reviewed scope", input.ReleaseID))}, nil, nil
	}
	for i := range rows {
		if rows[i].slot == canonical.slot {
			continue
		}
		if !sameReviewedScope(canonical.request, rows[i].request) {
			violations = append(violations, codeReviewRefusal(fmt.Sprintf(
				"release %s: reviewer %q reviewed a different scope than the static reviewer; re-run every reviewer against the deploy commit's base and roster",
				input.ReleaseID, rows[i].slot)))
		}
	}
	if len(violations) != 0 {
		return violations, nil, nil
	}

	// Vetoes and deferrals: every HIGH/CRITICAL finding from ANY validated row
	// must be covered by an audited deferral bound to that row and finding. An
	// approval never offsets another row's veto.
	submitted := make(map[string]releasecode.Deferral, len(ev.Deferrals))
	for _, deferral := range ev.Deferrals {
		if _, exists := submitted[deferral.Finding]; exists {
			violations = append(violations, codeReviewRefusal(fmt.Sprintf("duplicate deferral for %q; supply one disposition per finding", deferral.Finding)))
			continue
		}
		submitted[deferral.Finding] = deferral
	}
	consumed := make(map[string]bool, len(ev.Deferrals))
	var drafts []releasecode.DeferralAuditDraft

	for i := range rows {
		row := &rows[i]
		violations = append(violations, v2RowVerdictRefusal(input, *row)...)
		blockers := 0
		for _, finding := range row.findings {
			if !review.IsScopedBlockingSeverity(finding.Severity) {
				if _, present := submitted[finding.ref]; present {
					violations = append(violations, codeReviewRefusal(fmt.Sprintf("finding %s does not block deploy; remove its deferral", finding.ref)))
				}
				continue
			}
			blockers++
			deferral, present := submitted[finding.ref]
			consumed[finding.ref] = true
			if err := checkFindingDeferrable(finding.StoredFinding()); err != nil {
				violations = append(violations, codeReviewRefusal(fmt.Sprintf("%s: %v", describeV2Finding(row.slot, finding), err)))
				continue
			}
			if !present {
				violations = append(violations, codeReviewRefusal(fmt.Sprintf(
					"%s: copy the finding reference and supply a deferral with --code-review-deferrals, or fix the finding and re-run the scoped review", describeV2Finding(row.slot, finding))))
				continue
			}
			if err := checkDeferralTask(input, deferral); err != nil {
				violations = append(violations, codeReviewRefusal(fmt.Sprintf("%s: %v", describeV2Finding(row.slot, finding), err)))
				continue
			}
			drafts = append(drafts, releasecode.DeferralAuditDraft{
				Deferral: deferral, ReleaseID: input.ReleaseID, ReviewResultID: row.result.ID,
				ReviewAttemptID: row.attempt.AttemptID, Operator: ev.DeferralOperator, DeployCommit: ev.DeployCommit,
			})
		}
		if row.disposition == releasecode.DispositionNeedsRevision && blockers == 0 {
			violations = append(violations, codeReviewRefusal(fmt.Sprintf(
				"release %s: reviewer %q is needs_revision with no CRITICAL or HIGH findings to defer; obtain a fresh complete review",
				input.ReleaseID, row.slot)))
		}
	}
	for _, deferral := range ev.Deferrals {
		if !consumed[deferral.Finding] {
			violations = append(violations, codeReviewRefusal(fmt.Sprintf(
				"finding %q is absent from the current per-reviewer rows at the deploy commit; copy the finding reference from the current gate refusal", deferral.Finding)))
		}
	}
	if len(violations) != 0 {
		return violations, nil, nil
	}

	// Independence and owner are checked on every validated row. They are
	// collected here so the refusal names the offending reviewer.
	for i := range rows {
		row := rows[i]
		if active := ev.ActiveProvider; row.evidence.Owner.PluginID != active.PluginID ||
			row.evidence.Owner.DiscoverySource != active.DiscoverySource || row.evidence.Owner.Component != ev.ActiveProviderComponent {
			violations = append(violations, codeReviewRefusal(fmt.Sprintf(
				"release %s: reviewer %q was recorded by %s/%s/%s, not the active review:code owner %s/%s/%s",
				input.ReleaseID, row.slot,
				row.evidence.Owner.PluginID, row.evidence.Owner.DiscoverySource, row.evidence.Owner.Component,
				ev.ActiveProvider.PluginID, ev.ActiveProvider.DiscoverySource, ev.ActiveProviderComponent)))
		}
		if claimants[strings.ToLower(strings.TrimSpace(row.evidence.ReviewerID))] {
			violations = append(violations, codeReviewRefusal(fmt.Sprintf(
				"release %s: reviewer %q is a claimant of a task in this release; an independent reviewer is required",
				input.ReleaseID, row.evidence.ReviewerID)))
		}
		if row.evidence.Model != "" && containsString(policy.ImplementerModels, row.evidence.Model) {
			violations = append(violations, codeReviewRefusal(fmt.Sprintf(
				"release %s: reviewer %q used declared implementer model %q", input.ReleaseID, row.slot, row.evidence.Model)))
		}
	}
	if len(violations) != 0 {
		return violations, nil, nil
	}

	// A per-reviewer pass records exactly one decision. Deferral advisories
	// ride alongside the accepted rows.
	for _, draft := range drafts {
		violations = append(violations, gate.Violation{
			Type: "code_review_deferral", Severity: "info",
			Description: fmt.Sprintf("validated deferral for finding %s with backlog task %s and named test %q", draft.Finding, draft.TaskID, draft.NamedTest),
		})
	}
	decision := &releasecode.ReleaseReviewDecisionDraft{
		ReleaseID:         input.ReleaseID,
		Target:            ev.DeployRoot,
		HeadCommit:        ev.DeployCommit,
		PolicySHA256:      policyDigest,
		SelectedResultIDs: selected,
		Outcome:           releasecode.ReleaseReviewDecisionApproved,
	}
	ev.LatestSourceSHA = canonical.result.SourceSHA
	return appendSourceAdvisory(violations, ev), drafts, decision
}

func v2BypassDecision(input ReleaseDeployInput) ([]gate.Violation, []releasecode.DeferralAuditDraft, *releasecode.ReleaseReviewDecisionDraft) {
	ev := input.CodeReview
	if len(ev.Deferrals) != 0 {
		return []gate.Violation{codeReviewRefusal("submit audited deferrals without the code-review skip flag")}, nil, nil
	}
	who := ev.AllowSkipOperator
	if who == "" {
		who = "(operator unknown)"
	}
	why := ev.AllowSkipReason
	if why == "" {
		why = "(no reason supplied)"
	}
	violation := gate.Violation{
		Type:     "code_review_bypass",
		Severity: "info",
		Description: fmt.Sprintf(
			"release %s deployed without release-scoped code review via --allow-skip-code-review (operator=%s, reason=%s); audit-log entry required",
			input.ReleaseID, who, why,
		),
	}
	decision := &releasecode.ReleaseReviewDecisionDraft{
		ReleaseID:    input.ReleaseID,
		Target:       ev.DeployRoot,
		HeadCommit:   ev.DeployCommit,
		Outcome:      releasecode.ReleaseReviewDecisionBypassed,
		Reasons:      []string{violation.Description},
		Operator:     ev.AllowSkipOperator,
		BypassReason: ev.AllowSkipReason,
	}
	return []gate.Violation{violation}, nil, decision
}

// validateV2Row loads and validates one attempt's result and evidence against
// the deploy scope. It refuses an unfinished attempt, a missing or
// undecodable row, a scope mismatch or a row that does not carry a verdict.
func validateV2Row(input ReleaseDeployInput, policy reviewchain.Policy, policyDigest string, attempt model.ReleaseReviewAttempt) (v2Row, error) {
	if attempt.State != model.ReleaseReviewAttemptFinalized || attempt.ResultID == "" {
		return v2Row{}, fmt.Errorf("latest attempt is not finalized with a verdict; finish the review or escalate")
	}
	if attempt.ProjectID != input.CodeReview.ProjectID || attempt.ReleaseID != input.ReleaseID {
		return v2Row{}, fmt.Errorf("attempt scope does not match the release")
	}
	if attempt.PolicySHA256 != policyDigest {
		return v2Row{}, fmt.Errorf("attempt policy digest does not match the policy at the deploy commit")
	}
	if len(attempt.RequestJSON) == 0 || attempt.RequestSHA256 == "" {
		return v2Row{}, fmt.Errorf("attempt carries no bound request")
	}
	request, err := decodeV2Request(attempt.RequestJSON, attempt.RequestSHA256)
	if err != nil {
		return v2Row{}, err
	}
	if err := validateV2Scope(input, request, policyDigest); err != nil {
		return v2Row{}, err
	}
	row := input.CodeReview.AttemptResults[attempt.ResultID]
	if row == nil {
		return v2Row{}, fmt.Errorf("attempt result %s is missing", attempt.ResultID)
	}
	evidence, err := releasecode.DecodeReviewEvidence(row.EvidenceJSON)
	if err != nil {
		return v2Row{}, fmt.Errorf("evidence is not a decodable version 2 row: %w", err)
	}
	if err := evidence.Validate(input.CodeReview.ProjectID, input.ReleaseID, row.Verdict); err != nil {
		return v2Row{}, err
	}
	if evidence.AttemptID != attempt.AttemptID || evidence.Slot != attempt.Slot {
		return v2Row{}, fmt.Errorf("evidence does not belong to the attempt")
	}
	if evidence.RequestSHA256 != attempt.RequestSHA256 || evidence.PolicySHA256 != policyDigest {
		return v2Row{}, fmt.Errorf("evidence digests do not match the attempt")
	}
	if err := validateV2Verdict(evidence, request); err != nil {
		return v2Row{}, err
	}
	findings, err := v2Findings(evidence, attempt.ResultID, row.FindingsJSON)
	if err != nil {
		return v2Row{}, err
	}
	return v2Row{
		slot: attempt.Slot, attempt: attempt, result: row, evidence: evidence,
		request: request, findings: findings, disposition: evidence.Disposition,
	}, nil
}

func validateV2Scope(input ReleaseDeployInput, request reviewer.Request, policyDigest string) error {
	ev := input.CodeReview
	switch {
	case request.ProjectID != ev.ProjectID:
		return fmt.Errorf("request project does not match the release")
	case request.ReleaseID != input.ReleaseID:
		return fmt.Errorf("request release does not match")
	case request.HeadCommit != ev.DeployCommit:
		return fmt.Errorf("review commit/root mismatch: request head does not match the deploy commit")
	case request.Root != ev.DeployRoot:
		return fmt.Errorf("review commit/root mismatch: request root does not match the deploy root")
	case request.PolicySHA256 != policyDigest:
		return fmt.Errorf("request policy digest does not match the policy at the deploy commit")
	}
	return nil
}

func validateV2Verdict(evidence releasecode.EvidenceV2, request reviewer.Request) error {
	// Identify an inability before the completeness check: an inability is
	// never complete, so otherwise the no-verdict case would be reported as a
	// generic incomplete verdict and its distinct refusal would be unreachable.
	if evidence.Disposition == releasecode.DispositionUnable {
		return fmt.Errorf("the latest attempt has no verdict (unable to evaluate): %s", evidence.Reason)
	}
	if !evidence.Complete {
		return fmt.Errorf("the verdict is not complete")
	}
	switch evidence.Disposition {
	case releasecode.DispositionStructural, releasecode.DispositionApproved,
		releasecode.DispositionNeedsRevision, releasecode.DispositionRejected:
		return nil
	default:
		return fmt.Errorf("unknown disposition %q", evidence.Disposition)
	}
}

// v2RowVerdictRefusal refuses a rejected row outright. Evidence validation
// already refuses a structural disposition from a non-deterministic reviewer,
// and deferral eligibility is handled by the caller.
func v2RowVerdictRefusal(input ReleaseDeployInput, row v2Row) []gate.Violation {
	if row.disposition == releasecode.DispositionRejected {
		return []gate.Violation{codeReviewRefusal(fmt.Sprintf(
			"release %s: reviewer %q rejected the deploy commit; fix the findings and re-run the scoped review",
			input.ReleaseID, row.slot))}
	}
	return nil
}

// sameReviewedScope compares two validated requests on the deploy-scoped
// fields. Reviewer identity and provider provenance legitimately differ.
func sameReviewedScope(a, b reviewer.Request) bool {
	return a.ProjectID == b.ProjectID && a.ReleaseID == b.ReleaseID &&
		a.BaseRef == b.BaseRef && a.HeadCommit == b.HeadCommit && a.Root == b.Root &&
		a.Guidance == b.Guidance && a.PolicySHA256 == b.PolicySHA256 &&
		equalStrings(a.Roster.TaskIDs, b.Roster.TaskIDs) && equalRosterFiles(a.Roster.Files, b.Roster.Files)
}

func decodeV2Request(raw []byte, digest string) (reviewer.Request, error) {
	var request reviewer.Request
	if err := json.Unmarshal(raw, &request); err != nil {
		return reviewer.Request{}, fmt.Errorf("stored request is not valid JSON: %w", err)
	}
	request.InputID = digest
	wire, err := json.Marshal(request)
	if err != nil {
		return reviewer.Request{}, fmt.Errorf("re-encoding stored request: %w", err)
	}
	return reviewer.DecodeRequest(wire)
}

func v2Findings(evidence releasecode.EvidenceV2, resultID, findingsJSON string) ([]v2Finding, error) {
	raw, err := decodeV2FindingObjects(findingsJSON)
	if err != nil {
		return nil, err
	}
	out := make([]v2Finding, 0, len(raw))
	for i, object := range raw {
		ref, err := releasecode.EvidenceFindingRef(evidence.Slot, evidence.AttemptID, resultID, i+1, object)
		if err != nil {
			return nil, err
		}
		var finding releasecode.EvidenceFinding
		if err := json.Unmarshal(object, &finding); err != nil {
			return nil, err
		}
		out = append(out, v2Finding{EvidenceFinding: finding, ref: ref})
	}
	return out, nil
}

// StoredFinding adapts a version 2 finding to the version 1 deferral
// eligibility checker. The ref is the reviewer-specific v2 reference.
func (f v2Finding) StoredFinding() releasecode.StoredFinding {
	return releasecode.StoredFinding{
		Finding: review.Finding{
			Severity: f.Severity, File: f.File, Message: f.Message,
			Category: f.Category, Line: f.Line,
		},
		Ref: f.ref,
	}
}

// decodeV2FindingObjects returns the raw finding objects from a stored findings
// array. A non-array or an absent array is no findings.
func decodeV2FindingObjects(findingsJSON string) ([]json.RawMessage, error) {
	if findingsJSON == "" {
		return []json.RawMessage{}, nil
	}
	var objects []json.RawMessage
	if err := json.Unmarshal([]byte(findingsJSON), &objects); err != nil || objects == nil {
		return nil, fmt.Errorf("findings are not a JSON array")
	}
	return objects, nil
}

func describeV2Finding(slot string, finding v2Finding) string {
	message := []rune(finding.Message)
	if len(message) > 160 {
		message = append(message[:157], '.', '.', '.')
	}
	return fmt.Sprintf("reviewer %q %s (%s / %q) %q", slot, finding.ref, review.NormalizeSeverity(finding.Severity), finding.Category, string(message))
}

func containsString(set []string, want string) bool {
	for _, s := range set {
		if s == want {
			return true
		}
	}
	return false
}

func equalStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func equalRosterFiles(a, b []reviewer.File) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func shortSHA(sha string) string {
	if len(sha) > 12 {
		return sha[:12]
	}
	return sha
}
