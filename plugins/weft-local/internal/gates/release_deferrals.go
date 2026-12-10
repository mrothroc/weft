package gates

import (
	"errors"
	"fmt"
	"strings"

	"wefthq.dev/weft/core/gate"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/releasecode"
	"wefthq.dev/weft/plugins/weft-local/internal/review"
)

type DeferralTaskEvidence struct {
	Task *model.Task
	Err  error
}

func checkCodeReviewDeferrals(input ReleaseDeployInput, evidence releasecode.Evidence) ([]gate.Violation, []releasecode.DeferralAuditDraft) {
	ev := input.CodeReview
	findings, err := releasecode.DecodeFindings(ev.LatestReviewID, ev.LatestFindingsJSON)
	if err != nil {
		return []gate.Violation{codeReviewRefusal(fmt.Sprintf("could not decode review findings for needs_revision: %v. %s", err, codeReviewRerun(input, evidence)))}, nil
	}

	submitted := make(map[string]releasecode.Deferral, len(ev.Deferrals))
	var violations []gate.Violation
	for _, deferral := range ev.Deferrals {
		if _, exists := submitted[deferral.Finding]; exists {
			violations = append(violations, codeReviewRefusal(fmt.Sprintf("duplicate deferral for %q; supply one disposition per finding", deferral.Finding)))
		}
		submitted[deferral.Finding] = deferral
	}

	var drafts []releasecode.DeferralAuditDraft
	blockers := 0
	for _, finding := range findings {
		deferral, present := submitted[finding.Ref]
		delete(submitted, finding.Ref)
		if !review.IsScopedBlockingSeverity(finding.Severity) {
			if present {
				violations = append(violations, codeReviewRefusal(fmt.Sprintf("finding %s does not block deploy; remove its deferral", finding.Ref)))
			}
			continue
		}
		blockers++
		if err := checkFindingDeferrable(finding); err != nil {
			violations = append(violations, codeReviewRefusal(fmt.Sprintf("%s: %v. %s", describeDeferralFinding(finding), err, codeReviewRerun(input, evidence))))
			continue
		}
		if !present {
			violations = append(violations, codeReviewRefusal(fmt.Sprintf("%s: copy the finding reference and supply a deferral with --code-review-deferrals, or fix the finding and re-run the scoped review", describeDeferralFinding(finding))))
			continue
		}
		if err := checkDeferralTask(input, deferral); err != nil {
			violations = append(violations, codeReviewRefusal(fmt.Sprintf("%s: %v", describeDeferralFinding(finding), err)))
			continue
		}
		drafts = append(drafts, releasecode.DeferralAuditDraft{
			Deferral: deferral, ReleaseID: input.ReleaseID, ReviewResultID: ev.LatestReviewID,
			ReviewAttemptID: evidence.AttemptID, Operator: ev.DeferralOperator, DeployCommit: ev.DeployCommit,
		})
	}
	for _, deferral := range ev.Deferrals {
		if _, unknown := submitted[deferral.Finding]; unknown {
			violations = append(violations, codeReviewRefusal(fmt.Sprintf("finding %q is absent from the latest review at the deploy commit; copy the finding reference from the current gate refusal", deferral.Finding)))
		}
	}
	if blockers == 0 {
		violations = append(violations, codeReviewRefusal(fmt.Sprintf("latest code review verdict is needs_revision with no CRITICAL or HIGH findings to defer. %s", codeReviewRerun(input, evidence))))
	}
	if len(violations) != 0 {
		return violations, nil
	}
	for _, draft := range drafts {
		violations = append(violations, gate.Violation{
			Type: "code_review_deferral", Severity: "info",
			Description: fmt.Sprintf("validated deferral for finding %s with backlog task %s and named test %q", draft.Finding, draft.TaskID, draft.NamedTest),
		})
	}
	return violations, drafts
}

func describeDeferralFinding(finding releasecode.StoredFinding) string {
	message := []rune(finding.Message)
	if len(message) > 160 {
		message = append(message[:157], '.', '.', '.')
	}
	return fmt.Sprintf("finding %s (%s / %q) %q", finding.Ref, review.NormalizeSeverity(finding.Severity), finding.Category, string(message))
}

func checkFindingDeferrable(finding releasecode.StoredFinding) error {
	if review.NormalizeSeverity(finding.Severity) == "CRITICAL" {
		return fmt.Errorf("CRITICAL findings cannot be deferred; fix the finding before deploying")
	}
	category := strings.ToLower(strings.TrimSpace(finding.Category))
	switch category {
	case "security", "isolation", "data loss", "data-loss", "data_loss":
		return fmt.Errorf("protected HIGH findings cannot be deferred; fix the finding before deploying")
	case "code quality", "testing", "best practices", "file integrity":
	default:
		return fmt.Errorf("unknown HIGH category %q; correct the category with the review provider or fix the finding and obtain a fresh review", finding.Category)
	}
	return nil
}

func checkDeferralTask(input ReleaseDeployInput, deferral releasecode.Deferral) error {
	if err := deferral.Validate(); err != nil {
		return err
	}
	ev := input.CodeReview
	if strings.TrimSpace(ev.DeferralOperator) == "" {
		return fmt.Errorf("supply the authorizing operator with --operator")
	}
	taskEvidence, found := ev.DeferralTasks[deferral.TaskID]
	if !found || errors.Is(taskEvidence.Err, model.ErrNotFound) {
		return fmt.Errorf("task %q was not found; link an open backlog task in this project", deferral.TaskID)
	}
	if taskEvidence.Err != nil {
		return fmt.Errorf("could not look up backlog task %q: %v; resolve the store error and retry", deferral.TaskID, taskEvidence.Err)
	}
	task := taskEvidence.Task
	if task == nil || task.ID != deferral.TaskID {
		return fmt.Errorf("could not look up backlog task %q: store returned inconsistent task evidence; resolve the store error and retry", deferral.TaskID)
	}
	if task.ProjectID != ev.ProjectID || task.ReleaseID == input.ReleaseID ||
		!model.IsTaskStatus(string(task.Status)) || task.Status == model.TaskStatusCompleted || task.Status == model.TaskStatusCancelled {
		return fmt.Errorf("task %q is ineligible; link an open backlog task in this project outside the deploy release", task.ID)
	}
	named, err := releasecode.CriteriaNameTest(task.AcceptanceCriteria, deferral.NamedTest)
	if err != nil {
		return fmt.Errorf("could not read acceptance criteria for test %q on task %q: %v; correct or restore the criteria and retry", deferral.NamedTest, task.ID, err)
	}
	if !named {
		return fmt.Errorf("task %q acceptance criteria do not name test %q; add the exact test name to the task criteria and retry", task.ID, deferral.NamedTest)
	}
	return nil
}

func codeReviewRefusal(message string) gate.Violation {
	return gate.Violation{Type: "code_review", Severity: "critical", Description: message}
}
