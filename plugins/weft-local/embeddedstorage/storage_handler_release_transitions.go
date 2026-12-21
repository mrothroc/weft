package embeddedstorage

// storage_handler_release_transitions.go — release-lifecycle gate
// plumbing extracted from storage_handler_releases.go. Holds the
// evidence builders (plan_review + release_shipped) and the gate
// runners that return coregate.GateResult per-gate results consumed
// by core/transition.Run.
//
// Lives in its own file so the release-CRUD handler stays focused on
// request decoding + entity store calls; gate wiring evolves more
// frequently and tends to bring its own imports + helpers. Splitting
// also keeps storage_handler_releases.go under the per-file line
// limit as an earlier code-review evidence subcheck plumbing grew it
// past the threshold.

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"

	coregate "wefthq.dev/weft/core/gate"
	"wefthq.dev/weft/core/plugin/transport"
	"wefthq.dev/weft/core/process"
	releasegate "wefthq.dev/weft/plugins/weft-local/internal/gates"
	plangate "wefthq.dev/weft/plugins/weft-local/internal/gates/plan"
	"wefthq.dev/weft/plugins/weft-local/internal/gates/remedy"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/releasecode"
	taskservice "wefthq.dev/weft/plugins/weft-local/internal/service"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	"wefthq.dev/weft/plugins/weft-local/internal/taskpolicy"
	pluginreview "wefthq.dev/weft/plugins/weft-local/review"
	"wefthq.dev/weft/plugins/weft-local/workflow"
)

func buildReleaseTransitionEvidence(ctx context.Context, store storage.Store, releaseID, fromStatus, toStatus string, intent taskservice.ReleaseTransitionIntent) (coregate.StageOutput, error) {
	switch {
	case fromStatus == "planned" && toStatus == "in_progress":
		return buildPlanReviewEvidence(ctx, store, releaseID)
	case fromStatus == "in_progress" && toStatus == "deployed":
		return buildReleaseDeployEvidence(ctx, store, releaseID, intent)
	default:
		return coregate.StageOutput{}, nil
	}
}

func buildPlanReviewEvidence(ctx context.Context, store storage.Store, releaseID string) (coregate.StageOutput, error) {
	input, _, err := plangate.LoadPlanInput(ctx, store, releaseID)
	if err != nil {
		return coregate.StageOutput{}, mapStoreError(err, "release")
	}
	return coregate.StageOutput{Data: input}, nil
}

func buildReleaseDeployEvidence(ctx context.Context, store storage.Store, releaseID string, intent taskservice.ReleaseTransitionIntent) (coregate.StageOutput, error) {
	tasks, err := store.ListTasks(ctx, storage.TaskFilter{ReleaseID: releaseID})
	if err != nil {
		return coregate.StageOutput{}, mapStoreError(err, "release")
	}

	completed := 0
	countable := 0
	var incomplete []string
	var designApprovals []releasegate.CompletedTaskDesignApproval
	reader, _ := store.(storage.TaskDesignCompletionReader)
	for _, t := range tasks {
		// Cancelled is terminal-but-not-completed: excluded from the
		// completeness basis (parity with cloud's TasksCompletedInput
		// contract: "Cancelled/archived tasks are excluded from the count
		// by the caller"). Counting a cancelled task as incomplete
		// false-positives the deploy gate; its disposition evidence lives
		// in the cancellation record, not a completion summary.
		if t.Status == model.TaskStatusCancelled {
			continue
		}
		countable++
		if t.Status == model.TaskStatusCompleted {
			completed++
			if reader == nil {
				return coregate.StageOutput{}, fmt.Errorf("release %s: task completion design audit is unavailable", releaseID)
			}
			approval, err := reader.GetTaskDesignCompletion(ctx, t.ID)
			if err != nil {
				return coregate.StageOutput{}, fmt.Errorf("release %s: reading design approval at completion for task %s: %w", releaseID, t.ID, err)
			}
			if approval != nil {
				designApprovals = append(designApprovals, releasegate.CompletedTaskDesignApproval{
					TaskID: t.ID, Source: approval.Source, ReceiptID: approval.ReceiptID,
				})
			}
			continue
		}
		if len(incomplete) < 5 {
			incomplete = append(incomplete, t.Title)
		}
	}

	// Load the release row ONCE; both the code-review subcheck (source_sha
	// snapshot) and the train-phase subcheck (labels + sibling ordering) need
	// it. The two subchecks deliberately differ in how they treat a load
	// error: code-review fails OPEN (its missing-verdict path already emits a
	// critical violation), while train-phase fails CLOSED (ordering is a
	// safety invariant). Capturing the single (release, error) pair here lets
	// each subcheck apply its own posture without a second round-trip.
	releaseRow, releaseLoadErr := store.GetRelease(ctx, releaseID)

	var targetResolution releasegate.Resolution
	if releaseLoadErr != nil || releaseRow == nil {
		targetResolution.Status = releasegate.ResolutionReleaseUnavailable
	} else {
		// A failed os.Getwd() is passed through as an empty cwd so the
		// resolver reports it as a refusal reason rather than letting the
		// caller skip the git leg.
		cwd, cwdErr := os.Getwd()
		if cwdErr != nil {
			cwd = ""
		}
		resolved, resolveErr := releasegate.ResolveTargetRepo(releaseRow.Labels, cwd)
		if resolveErr != nil {
			return coregate.StageOutput{}, fmt.Errorf("resolve release target repository: %w", resolveErr)
		}
		targetResolution = resolved
	}

	// Release-scoped code-review evidence (Q1/Q2/Q3/Q4). The
	// release_shipped subcheck consumes this; see
	// plugins/weft-local/internal/gates/release_shipped.go for the
	// field-by-field contract.
	//
	// ReleaseSourceSHA is populated from the release row. An earlier
	// change shipped the canonical wire helper and migration 0030
	// added the persistence column;
	// ReviewResultService.CacheResult snapshots the source_sha onto
	// the release whenever a release-scoped code review is cached.
	// Q4 staleness fires when the release's snapshot drifts from the
	// latest review's source_sha (e.g. an out-of-band release update
	// or a future deploy-time recompute moves them apart). When the
	// release predates migration 0030 (source_sha == "") the Q4 check
	// short-circuits to "no comparison possible" — documented LOCAL
	// DORMANT degradation, not a regression.
	codeReview := releasegate.CodeReviewEvidence{
		Required:          true,
		AllowSkipFlag:     intent.AllowSkipCodeReview,
		AllowSkipOperator: intent.Operator,
		AllowSkipReason:   intent.Reason,
	}
	if releaseRow != nil {
		codeReview.ProjectID = releaseRow.ProjectID
	}
	if len(targetResolution.Roots) == 1 {
		root, err := filepath.EvalSymlinks(targetResolution.Roots[0])
		if err != nil {
			codeReview.ReadError = err.Error()
		} else {
			codeReview.DeployRoot = root
			codeReview.DeployCommit, err = releasecode.Head(ctx, root)
			if err != nil {
				codeReview.ReadError = err.Error()
			}
		}
	}
	if !intent.AllowSkipCodeReview {
		provider, err := releasecode.ActiveProvider(ctx)
		if err != nil {
			codeReview.ProviderError = err.Error()
		}
		codeReview.ActiveProvider = provider
		codeReview.ActiveProviderComponent = activeReviewCodeComponent(ctx)
		if releaseLoadErr != nil {
			// Fail-open on release-lookup error so a flaky storage hit
			// doesn't hard-block deploys with a confusing "release not
			// found" gate failure; the verdict-empty path still
			// surfaces a critical violation, which gives the operator
			// the same signal without conflating storage failures
			// with the evidence shape.
			slog.WarnContext(ctx, "release_shipped: failed to load release for source_sha snapshot",
				"release_id", releaseID,
				"error", releaseLoadErr,
			)
		} else if releaseRow != nil {
			codeReview.ReleaseSourceSHA = releaseRow.SourceSHA
		}

		latest, lookupErr := store.GetLatestReviewResult(ctx, releaseID, model.ReviewTypeCode)
		if lookupErr != nil {
			codeReview.ReadError = lookupErr.Error()
			// Fail closed: ReadError makes the gate refuse deployment and
			// report the storage failure separately from missing evidence.
			slog.WarnContext(ctx, "release_shipped: failed to load latest release-scoped code review",
				"release_id", releaseID,
				"error", lookupErr,
			)
		} else if latest != nil {
			codeReview.LatestEvidenceJSON = latest.EvidenceJSON
			codeReview.LatestReviewID = latest.ID
			codeReview.LatestFindingsJSON = latest.FindingsJSON
			codeReview.LatestVerdict = latest.Verdict
			codeReview.LatestSourceSHA = latest.SourceSHA
			codeReview.LatestReviewedAt = latest.ReviewedAt
		}
	}

	// Version 2 path selection. Any per-reviewer attempt row at all commits
	// this release to the version 2 policy; the version 1 evidence read above
	// is only consulted when the release has no attempt. The read is a required
	// part of the store, so there is no "store lacks the read" branch: a failing
	// read refuses rather than silently downgrading to version 1.
	attempts, attemptsErr := store.LatestReleaseReviewAttempts(ctx, releaseID)
	switch {
	case attemptsErr != nil:
		codeReview.AttemptsReadError = attemptsErr.Error()
		slog.WarnContext(ctx, "release_shipped: failed to read per-reviewer release review attempts",
			"release_id", releaseID, "error", attemptsErr)
	case len(attempts) != 0:
		codeReview.HasAttempts = true
		codeReview.Attempts = attempts
		codeReview.AttemptResults = make(map[string]*model.ReviewResult, len(attempts))
		for _, attempt := range attempts {
			if attempt.ResultID == "" {
				continue
			}
			row, rowErr := store.GetReviewResult(ctx, attempt.ResultID)
			if rowErr != nil {
				codeReview.AttemptsReadError = rowErr.Error()
				break
			}
			codeReview.AttemptResults[attempt.ResultID] = row
		}
		for _, t := range tasks {
			if claim := strings.TrimSpace(t.ClaimedBy); claim != "" {
				codeReview.Claimants = append(codeReview.Claimants, claim)
			}
		}
	}

	if len(intent.Deferrals) != 0 {
		codeReview.DeferralOperator = intent.Operator
		codeReview.Deferrals = intent.Deferrals
		codeReview.DeferralTasks = make(map[string]releasegate.DeferralTaskEvidence)
		for _, deferral := range intent.Deferrals {
			if _, loaded := codeReview.DeferralTasks[deferral.TaskID]; !loaded {
				task, err := store.GetTask(ctx, deferral.TaskID)
				codeReview.DeferralTasks[deferral.TaskID] = releasegate.DeferralTaskEvidence{Task: task, Err: err}
			}
		}
	}

	// Release-dependency evidence: release ordering comes only from explicit
	// release dependencies (train: and phase: labels block nothing). This
	// subcheck fails CLOSED on every lookup failure: letting a release deploy
	// because a dependency lookup flaked would silently violate the order the
	// operator declared.
	dependencyOrder := releaseDependencyEvidence(ctx, store, releaseID, releaseRow, releaseLoadErr)

	return coregate.StageOutput{
		Data: releasegate.ReleaseDeployInput{
			ReleaseID:                releaseID,
			TaskCount:                countable,
			CompletedTaskCount:       completed,
			CompletedDesignApprovals: designApprovals,
			IncompleteTaskTitles:     incomplete,
			Resolution:               targetResolution,
			CodeReview:               codeReview,
			DependencyOrder:          dependencyOrder,
		},
	}, nil
}

// releaseDependencyEvidence evaluates the releases rel depends on against the
// success terminal states of the release lifecycle, read from its definition
// (today deployed and archived). A dependency orders deploys only; it never
// gates claims. Every failure to establish the answer blocks the deploy.
func releaseDependencyEvidence(ctx context.Context, store storage.Store, releaseID string, rel *model.Release, relErr error) releasegate.ReleaseDependencyEvidence {
	blocked := func(format string, args ...any) releasegate.ReleaseDependencyEvidence {
		reason := fmt.Sprintf(format, args...)
		slog.WarnContext(ctx, "release_shipped: release dependencies unverifiable", "release_id", releaseID, "reason", reason)
		return releasegate.ReleaseDependencyEvidence{Blocked: true, Reason: reason}
	}
	if relErr != nil || rel == nil {
		return blocked("release %s: could not load the release to verify its dependencies (%v); resolve the storage error and retry the deploy", releaseID, notFoundIfNil(relErr))
	}
	satisfied, err := releaseSuccessTerminals()
	if err != nil {
		return blocked("release %s: could not load the release lifecycle to verify its dependencies (%v); retry the deploy", releaseID, err)
	}
	deps, err := store.ListReleaseDependencies(ctx, storage.ReleaseDependencyFilter{ReleaseID: releaseID})
	if err != nil {
		return blocked("release %s: could not list the releases it depends on (%v); resolve the storage error and retry the deploy", releaseID, err)
	}
	blockers := make([]model.Release, 0, len(deps))
	for _, dep := range deps {
		b, err := store.GetRelease(ctx, dep.DependsOnReleaseID)
		if err != nil {
			return blocked("release %s: could not load depended-on release %s (%v); resolve the storage error, or remove the dependency with `weft releases remove_dep`, and retry the deploy", releaseID, dep.DependsOnReleaseID, err)
		}
		if b == nil {
			return blocked("release %s: depended-on release %s was not found; remove the dependency with `weft releases remove_dep` and retry the deploy", releaseID, dep.DependsOnReleaseID)
		}
		blockers = append(blockers, *b)
	}
	ev := taskpolicy.EvaluateReleaseDependencies(rel, blockers, satisfied)
	return releasegate.ReleaseDependencyEvidence{Blocked: ev.Blocked, Reason: ev.Reason, ArchivedBlockers: ev.ArchivedBlockers}
}

// releaseSuccessTerminals returns the release statuses that are success
// terminal states of the release lifecycle definition. The set is read from
// the served release-lifecycle definition, never hard-coded.
func releaseSuccessTerminals() (map[string]bool, error) {
	def, err := cachedReleaseLifecycleDefinition()
	if err != nil {
		return nil, err
	}
	return successTerminalsOf(def), nil
}

// successTerminalsOf derives the success-terminal status names from a parsed
// process definition. It is split out so a test can feed a fixture definition
// and prove the derived set drives the dependency verdict.
func successTerminalsOf(def *process.ProcessDefinition) map[string]bool {
	out := map[string]bool{}
	for name, state := range def.States {
		if state.Terminal && state.TerminalKind == process.TerminalKindSuccess {
			out[name] = true
		}
	}
	return out
}

func notFoundIfNil(err error) error {
	if err == nil {
		return model.ErrNotFound
	}
	return err
}

func runPlanReviewGate(ctx context.Context, evidence coregate.StageOutput) (coregate.GateResult, error) {
	input, ok := evidence.Data.(plangate.PlanInput)
	if !ok {
		return coregate.GateResult{}, fmt.Errorf("plan_review: expected plangate.PlanInput, got %T", evidence.Data)
	}
	if len(input.Tasks) == 0 {
		project := input.Release.ProjectID
		if project == "" {
			project = "<project-id>"
		}
		release := input.Release.ID
		if release == "" {
			release = "<release-id>"
		}
		return coregate.GateResult{
			Passed: false,
			Violations: []coregate.Violation{{
				Type:        "Task Definition",
				Severity:    "CRITICAL",
				Description: "release plan has no tasks",
				Remedy:      remedy.TasksCreate(project, release),
			}},
		}, nil
	}

	pipeline := pluginreview.NewPipeline(
		"plan_review",
		plangate.PlanDimensions,
		plangate.AdvisoryBudgetForInput(input),
		plangate.ReleaseReviewGates()...,
	)
	res, err := pipeline.Run(ctx, input)
	if err != nil {
		return coregate.GateResult{}, err
	}

	violations := make([]coregate.Violation, 0, len(res.Findings))
	annotations := make([]any, 0, len(res.Findings))
	for _, finding := range res.Findings {
		violation := coregate.Violation{
			Type: finding.Category, Severity: finding.Severity, Description: finding.Message, Remedy: finding.Remedy,
		}
		var annotation any
		switch {
		case finding.RuleID != "":
			violation.Type = finding.RuleID
			annotation = finding
		case finding.ActionClass != "":
			annotation = workflow.ViolationPolicy{ActionClass: finding.ActionClass}
		}
		violations = append(violations, violation)
		annotations = append(annotations, annotation)
	}

	return coregate.GateResult{
		Passed:      res.Disposition == pluginreview.DispositionApproved,
		Violations:  violations,
		Annotations: annotations,
	}, nil
}

func runReleaseShippedGate(ctx context.Context, evidence coregate.StageOutput) (coregate.GateResult, error) {
	return releasegate.NewReleaseShippedGate().Check(ctx, evidence)
}

// activeReviewCodeComponent returns the admitted active review:code provider's
// component id for the version 2 owner comparison. An absent or ambiguous
// runtime context yields the empty string, which the version 2 gate treats as
// an owner mismatch.
func activeReviewCodeComponent(ctx context.Context) string {
	snapshot, err := transport.RuntimeContextFromContext(ctx)
	if err != nil {
		return ""
	}
	providers := snapshot.Capabilities["review:code"]
	if len(providers) != 1 {
		return ""
	}
	return providers[0].Component
}
