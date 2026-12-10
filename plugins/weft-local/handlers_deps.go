package weftlocal

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	coregate "wefthq.dev/weft/core/gate"
	"wefthq.dev/weft/internal/daemon/escalation"
	"wefthq.dev/weft/internal/provenance"
	plugingates "wefthq.dev/weft/plugins/weft-local/internal/gates"
	plangate "wefthq.dev/weft/plugins/weft-local/internal/gates/plan"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	pluginreview "wefthq.dev/weft/plugins/weft-local/internal/review"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	plancontract "wefthq.dev/weft/sdlc-contract/plangate"
)

// mergeDedupByCreatedAt returns the union of a and b with duplicate entries
// (same id) collapsed to one, ordered by created-at descending. It is used by
// the list_deps "all directions" case, which unions two direction-scoped
// dependency queries whose only possible overlap is a self-edge.
func mergeDedupByCreatedAt[T any](a, b []T, key func(T) (id string, createdAt time.Time)) []T {
	merged := make([]T, 0, len(a)+len(b))
	seen := make(map[string]struct{}, len(a)+len(b))
	for _, group := range [][]T{a, b} {
		for _, item := range group {
			id, _ := key(item)
			if _, ok := seen[id]; ok {
				continue
			}
			seen[id] = struct{}{}
			merged = append(merged, item)
		}
	}
	sort.SliceStable(merged, func(i, j int) bool {
		_, ci := key(merged[i])
		_, cj := key(merged[j])
		return ci.After(cj)
	})
	return merged
}

type trainReviewEntry struct {
	structuralReviewReport
	ReleaseID        string                 `json:"release_id"`
	Name             string                 `json:"name"`
	Status           string                 `json:"status"`
	Outcome          string                 `json:"outcome"`
	CanTransition    bool                   `json:"can_transition"`
	BlockingFindings int                    `json:"blocking_findings"`
	AdvisoryFindings int                    `json:"advisory_findings"`
	Source           string                 `json:"source,omitempty"`
	Provider         string                 `json:"provider,omitempty"`
	Mode             string                 `json:"mode,omitempty"`
	Trust            string                 `json:"trust,omitempty"`
	ReviewKind       string                 `json:"review_kind,omitempty"`
	ReviewSource     *provenance.SourceInfo `json:"review_source,omitempty"`
	Error            string                 `json:"error,omitempty"`
}

// setProvenance stamps the normalized provenance block onto the entry so
// each per-release train result carries the same source/provider/mode/trust
// /review_kind shape releases.review emits, instead of a bare source:local.
func (e *trainReviewEntry) setProvenance(info provenance.SourceInfo) {
	e.Source = info.Source
	e.Provider = info.Provider
	e.Mode = info.Mode
	e.Trust = info.Trust
	e.ReviewKind = info.ReviewKind
	e.ReviewSource = &info
}

func (p *Plugin) registerTaskDepHandlers() {
	type taskDepParams struct {
		Action          string `json:"action"`
		TaskID          string `json:"task_id,omitempty"`
		DependsOnTaskID string `json:"depends_on_task_id,omitempty"`
		ID              string `json:"id,omitempty"`
		// DependencyID is an accepted alias for ID in remove_dep so that callers
		// using the field name returned by add_dep ("id") and callers using the
		// descriptive name ("dependency_id") both work.
		DependencyID string `json:"dependency_id,omitempty"`
		// EscalationID is the canonical id-flag name for resolve_escalation;
		// the legacy bare `id` remains an accepted alias (canonical wins).
		EscalationID string `json:"escalation_id,omitempty"`
		Answer       string `json:"answer,omitempty"`
		Direction    string `json:"direction,omitempty"` // "blocked_by", "blocks", or "" (both)
		Limit        int    `json:"limit,omitempty"`
		Offset       int    `json:"offset,omitempty"`
	}

	registerHandler(p, "tasks", "add_dep", "task_dependency", func(ctx context.Context, req taskDepParams) (HandlerResult, error) {
		dep, err := p.services.entity.TaskDeps.AddDependency(ctx, model.CreateTaskDependency{
			TaskID:          req.TaskID,
			DependsOnTaskID: req.DependsOnTaskID,
		})
		if err != nil {
			return HandlerResult{}, err
		}
		return result(dep), nil
	})

	registerHandler(p, "tasks", "remove_dep", "task_dependency", func(ctx context.Context, req taskDepParams) (HandlerResult, error) {
		// Canonical dependency_id with legacy `id` accepted as an alias
		// (canonical wins when both are supplied).
		depID := coalesceID(req.DependencyID, req.ID)
		if err := p.services.entity.TaskDeps.RemoveDependency(ctx, depID); err != nil {
			return HandlerResult{}, err
		}
		return deletedResult(), nil
	})

	registerHandler(p, "tasks", "list_deps", "task_dependency", func(ctx context.Context, req taskDepParams) (HandlerResult, error) {
		// direction controls the traversal direction:
		//   "blocks"     — tasks that depend ON req.TaskID (req.TaskID is the blocker)
		//   "blocked_by" — tasks that req.TaskID depends on (req.TaskID is the blocked task)
		//   ""  / "all"  — both directions combined
		switch req.Direction {
		case "blocks":
			// A depends on TaskID → TaskID blocks A → filter where DependsOnTaskID=TaskID
			deps, err := p.services.entity.TaskDeps.ListDependencies(ctx, storage.TaskDependencyFilter{
				DependsOnTaskID: req.TaskID,
			})
			if err != nil {
				return HandlerResult{}, err
			}
			return result(deps), nil
		case "blocked_by":
			// TaskID depends on something → filter where TaskID=TaskID
			deps, err := p.services.entity.TaskDeps.ListDependencies(ctx, storage.TaskDependencyFilter{
				TaskID: req.TaskID,
			})
			if err != nil {
				return HandlerResult{}, err
			}
			return result(deps), nil
		default:
			// Return all deps in both directions for this task: the union of
			// outgoing edges (task_id = TaskID) and incoming edges
			// (depends_on_task_id = TaskID). A single AND-filtered query matches
			// only one direction, so we merge two direction-scoped queries and
			// dedup by dependency ID.
			outgoing, err := p.services.entity.TaskDeps.ListDependencies(ctx, storage.TaskDependencyFilter{
				TaskID: req.TaskID,
			})
			if err != nil {
				return HandlerResult{}, err
			}
			incoming, err := p.services.entity.TaskDeps.ListDependencies(ctx, storage.TaskDependencyFilter{
				DependsOnTaskID: req.TaskID,
			})
			if err != nil {
				return HandlerResult{}, err
			}
			return result(mergeDedupByCreatedAt(outgoing, incoming, func(d model.TaskDependency) (string, time.Time) {
				return d.ID, d.CreatedAt
			})), nil
		}
	})

	registerHandler(p, "tasks", "list_escalations", "task_escalation", func(ctx context.Context, req taskDepParams) (HandlerResult, error) {
		if p.escStore == nil {
			return listResult([]*escalation.Escalation{}), nil
		}
		pending, err := p.escStore.ListPendingEscalations(ctx)
		if err != nil {
			return HandlerResult{}, fmt.Errorf("listing escalations: %w", err)
		}
		if req.TaskID != "" {
			var filtered []*escalation.Escalation
			for _, esc := range pending {
				if esc.TaskID == req.TaskID {
					filtered = append(filtered, esc)
				}
			}
			if filtered == nil {
				filtered = []*escalation.Escalation{}
			}
			return listResult(filtered), nil
		}
		if pending == nil {
			pending = []*escalation.Escalation{}
		}
		return listResult(pending), nil
	})

	registerHandler(p, "tasks", "resolve_escalation", "task_escalation", func(ctx context.Context, req taskDepParams) (HandlerResult, error) {
		if p.escStore == nil {
			return HandlerResult{}, &ProtocolError{Code: "FAILED_PRECONDITION", Message: "escalation store unavailable: no project root or escalation store configured"}
		}
		// Canonical escalation_id wins over the legacy `id` alias when both
		// are supplied (id-flag naming convention), matching remove_dep's
		// coalesceID(DependencyID, ID).
		escID := coalesceID(req.EscalationID, req.ID)
		answer := req.Answer
		// The stdio plugin protocol does not carry a per-request resolver
		// identity, so escalations resolved through this surface are
		// attributed to the generic "operator" actor — matching the gate
		// input below.
		const resolvedBy = "operator"
		gateInput := plugingates.EscalationResolutionInput{
			EscalationID:     escID,
			ResolutionText:   answer,
			ResolutionOption: -1,
			ResolvedBy:       resolvedBy,
		}
		gateResult, err := plugingates.NewEscalationResolutionCompleteGate().Check(ctx, coregate.StageOutput{Data: gateInput})
		if err != nil {
			return HandlerResult{}, &ProtocolError{Code: "GATE_FAILED", Message: fmt.Sprintf("escalation resolution gate failed: %v", err)}
		}
		if !gateResult.Passed {
			msgs := make([]string, 0, len(gateResult.Violations))
			for _, v := range gateResult.Violations {
				msgs = append(msgs, fmt.Sprintf("[%s] %s", v.Severity, v.Description))
			}
			return HandlerResult{}, &ProtocolError{Code: "GATE_BLOCKED", Message: strings.Join(msgs, "; ")}
		}
		resolved, err := p.escStore.ResolveEscalation(ctx, escID, answer, resolvedBy)
		if err != nil {
			if errors.Is(err, escalation.ErrNotFound) {
				return HandlerResult{}, &ProtocolError{Code: "NOT_FOUND", Message: fmt.Sprintf("escalation %s not found in this project root", escID)}
			}
			return HandlerResult{}, fmt.Errorf("resolving escalation: %w", err)
		}
		return result(resolved), nil
	})
}

func (p *Plugin) registerReleaseDepHandlers() {
	type releaseDepParams struct {
		Action             string `json:"action"`
		ReleaseID          string `json:"release_id,omitempty"`
		DependsOnReleaseID string `json:"depends_on_release_id,omitempty"`
		ID                 string `json:"id,omitempty"`
		// DependencyID is an accepted alias for ID in remove_dep so that callers
		// using the field name returned by add_dep ("id") and callers using the
		// descriptive name ("dependency_id") both work.
		DependencyID string `json:"dependency_id,omitempty"`
		Direction    string `json:"direction,omitempty"` // "blocked_by", "blocks", or "" (both)
	}

	type releaseReviewParams struct {
		Action    string `json:"action"`
		ID        string `json:"id,omitempty"`
		ReleaseID string `json:"release_id,omitempty"` // canonical id flag; legacy `id` accepted via coalesceID
		Async     bool   `json:"async,omitempty"`
	}

	// releaseReviewStatusParams carries the review_status poll arguments. The
	// action is named review_status (not status) to disambiguate from the
	// release `status` attribute used as a list/create/update filter.
	type releaseReviewStatusParams struct {
		Action    string `json:"action"`
		SessionID string `json:"session_id,omitempty"`
		Cursor    int    `json:"cursor,omitempty"`
	}

	type releaseTrainReviewParams struct {
		Action      string `json:"action"`
		TrainLabel  string `json:"train_label,omitempty"`
		Label       string `json:"label,omitempty"`
		ProjectID   string `json:"project_id,omitempty"`
		Status      string `json:"status,omitempty"`
		Concurrency int    `json:"concurrency,omitempty"`
	}

	registerHandler(p, "releases", "add_dep", "release_dependency", func(ctx context.Context, req releaseDepParams) (HandlerResult, error) {
		dep, err := p.services.entity.ReleaseDeps.AddDependency(ctx, model.CreateReleaseDependency{
			ReleaseID:          req.ReleaseID,
			DependsOnReleaseID: req.DependsOnReleaseID,
		})
		if err != nil {
			return HandlerResult{}, err
		}
		return result(dep), nil
	})

	registerHandler(p, "releases", "remove_dep", "release_dependency", func(ctx context.Context, req releaseDepParams) (HandlerResult, error) {
		// Canonical dependency_id with legacy `id` accepted as an alias
		// (canonical wins when both are supplied).
		depID := coalesceID(req.DependencyID, req.ID)
		if err := p.services.entity.ReleaseDeps.RemoveDependency(ctx, depID); err != nil {
			return HandlerResult{}, err
		}
		return deletedResult(), nil
	})

	registerHandler(p, "releases", "list_deps", "release_dependency", func(ctx context.Context, req releaseDepParams) (HandlerResult, error) {
		// direction controls the traversal direction:
		//   "blocks"     — releases that depend ON req.ReleaseID
		//   "blocked_by" — releases that req.ReleaseID depends on
		//   "" / "all"   — both directions combined
		switch req.Direction {
		case "blocks":
			deps, err := p.services.entity.ReleaseDeps.ListDependencies(ctx, storage.ReleaseDependencyFilter{
				DependsOnReleaseID: req.ReleaseID,
			})
			if err != nil {
				return HandlerResult{}, err
			}
			return result(deps), nil
		case "blocked_by":
			deps, err := p.services.entity.ReleaseDeps.ListDependencies(ctx, storage.ReleaseDependencyFilter{
				ReleaseID: req.ReleaseID,
			})
			if err != nil {
				return HandlerResult{}, err
			}
			return result(deps), nil
		default:
			// Return all deps in both directions for this release: the union of
			// outgoing edges (release_id = ReleaseID) and incoming edges
			// (depends_on_release_id = ReleaseID). A single AND-filtered query
			// matches only one direction, so we merge two direction-scoped queries
			// and dedup by dependency ID.
			outgoing, err := p.services.entity.ReleaseDeps.ListDependencies(ctx, storage.ReleaseDependencyFilter{
				ReleaseID: req.ReleaseID,
			})
			if err != nil {
				return HandlerResult{}, err
			}
			incoming, err := p.services.entity.ReleaseDeps.ListDependencies(ctx, storage.ReleaseDependencyFilter{
				DependsOnReleaseID: req.ReleaseID,
			})
			if err != nil {
				return HandlerResult{}, err
			}
			return result(mergeDedupByCreatedAt(outgoing, incoming, func(d model.ReleaseDependency) (string, time.Time) {
				return d.ID, d.CreatedAt
			})), nil
		}
	})

	registerHandler(p, "releases", "review", "release_review", func(ctx context.Context, req releaseReviewParams) (HandlerResult, error) {
		releaseID := coalesceID(req.ReleaseID, req.ID)
		input, tasks, err := plangate.LoadPlanInput(ctx, p.store, releaseID)
		if err != nil {
			return HandlerResult{}, err
		}
		reviewResult, checks, err := runLocalPlanReviewPipeline(ctx, input)
		if err != nil {
			return HandlerResult{}, fmt.Errorf("plan review pipeline failed: %w", err)
		}
		sourceInfo := provenance.NormalizeSource(reviewResult.Source, "plan_review")
		resp := map[string]any{
			"passed":        reviewResult.Disposition == pluginreview.DispositionApproved,
			"disposition":   reviewResult.Disposition,
			"findings":      reviewResult.Findings,
			"task_scores":   releaseTaskScores(tasks),
			"source":        sourceInfo.Source,
			"review_source": sourceInfo,
			"provider":      sourceInfo.Provider,
			"mode":          sourceInfo.Mode,
			"trust":         sourceInfo.Trust,
			"review_kind":   sourceInfo.ReviewKind,
			"plugin_source": "weft-local",
		}
		planStructuralReport(checks, reviewResult.Disposition).addTo(resp)
		// When the caller opted into --async, return the synchronous result
		// wrapped in the async envelope (fresh session_id + done=true) so the
		// CLI/agent gets the same response shape a cloud review provider emits.
		if req.Async {
			return result(wrapAsyncReview("plan_review", resp)), nil
		}
		return result(resp), nil
	}, func(req releaseReviewParams) error {
		return requireFields(field("release_id", coalesceID(req.ReleaseID, req.ID)))
	})

	// releases.review_status: poll an async plan-review session. weft-local
	// reviews are synchronous (the review handler returns the result inline
	// under a session_id), so this returns a well-formed terminal status
	// envelope for the polled session rather than streaming pending progress.
	registerHandler(p, "releases", "review_status", "release_review", func(ctx context.Context, req releaseReviewStatusParams) (HandlerResult, error) {
		return result(localReviewStatus(req.SessionID, req.Cursor)), nil
	})

	registerHandler(p, "releases", "review_train", "release_review", func(ctx context.Context, req releaseTrainReviewParams) (HandlerResult, error) {
		label := strings.TrimSpace(req.TrainLabel)
		if label == "" {
			label = strings.TrimSpace(req.Label)
		}
		if label == "" {
			return HandlerResult{}, invalidParams("train_label or label is required for review_train")
		}
		if !strings.HasPrefix(label, "train:") {
			label = "train:" + label
		}

		concurrency := resolveTrainReviewConcurrency(req.Concurrency)
		releases, err := p.services.entity.Releases.List(ctx, storage.ReleaseFilter{
			ProjectID: req.ProjectID,
			Status:    req.Status,
			Label:     label,
			Limit:     200,
		})
		if err != nil {
			return HandlerResult{}, fmt.Errorf("listing releases: %w", err)
		}
		sort.Slice(releases, func(i, j int) bool {
			if releases[i].CreatedAt.Equal(releases[j].CreatedAt) {
				return releases[i].ID < releases[j].ID
			}
			return releases[i].CreatedAt.Before(releases[j].CreatedAt)
		})

		results := make([]trainReviewEntry, len(releases))
		sem := make(chan struct{}, concurrency)
		var wg sync.WaitGroup
		for i := range releases {
			i := i
			rel := releases[i]
			wg.Add(1)
			go func() {
				defer wg.Done()
				select {
				case sem <- struct{}{}:
					defer func() { <-sem }()
				case <-ctx.Done():
					results[i] = trainReviewEntry{
						ReleaseID: rel.ID, Name: rel.Name, Status: rel.Status, Outcome: "ERROR", Error: ctx.Err().Error(),
						structuralReviewReport: planStructuralReport(nil, ""),
					}
					return
				}
				results[i] = reviewOneTrainRelease(ctx, p, rel)
			}()
		}
		wg.Wait()

		var approved, blocked, failed int
		checkNames := []string{}
		seenChecks := make(map[string]bool)
		for _, entry := range results {
			for _, name := range entry.ChecksRun {
				if !seenChecks[name] {
					seenChecks[name] = true
					checkNames = append(checkNames, name)
				}
			}
			switch {
			case entry.Error != "":
				failed++
			case entry.CanTransition:
				approved++
			default:
				blocked++
			}
		}

		aggSource := provenance.NormalizeSource("local", "plan_review")
		resp := map[string]any{
			"train_label":   label,
			"concurrency":   concurrency,
			"count":         len(releases),
			"results":       results,
			"summary":       map[string]any{"approved": approved, "blocked": blocked, "failed": failed},
			"source":        aggSource.Source,
			"review_source": aggSource,
			"provider":      aggSource.Provider,
			"mode":          aggSource.Mode,
			"trust":         aggSource.Trust,
			"review_kind":   aggSource.ReviewKind,
			"plugin_source": "weft-local",
		}
		scope := newStructuralReviewScope(checkNames, planReviewLimitation)
		if len(checkNames) == 0 {
			scope.Limitations = append(scope.Limitations, "No release plan was evaluated.")
		}
		scope.addTo(resp)
		return result(resp), nil
	})
}

// resolveTrainReviewConcurrency resolves the protocol handler's bounded
// worker pool size. A zero explicit value means the JSON field was omitted.
func resolveTrainReviewConcurrency(explicit int) int {
	n := explicit
	if n == 0 {
		n = 3
		if v := strings.TrimSpace(os.Getenv("WEFT_REVIEW_TRAIN_CONCURRENCY")); v != "" {
			parsed, err := strconv.Atoi(v)
			if err != nil {
				slog.Warn("ignoring invalid WEFT_REVIEW_TRAIN_CONCURRENCY; falling back to default",
					"value", v,
					"default", 3)
			} else {
				n = parsed
			}
		}
	}
	if n < 1 {
		return 1
	}
	if n > 10 {
		return 10
	}
	return n
}

// runLocalPlanReviewPipeline evaluates the release snapshot for standalone and
// train reviews and records which checks could complete.
func runLocalPlanReviewPipeline(ctx context.Context, input plangate.PlanInput) (*pluginreview.ReviewResult, []pluginreview.StructuralCheck, error) {
	var checks []pluginreview.StructuralCheck
	gates := plangate.ReleaseReviewGates()
	for i, gate := range gates {
		check := planReviewCheck{Gate: gate, checks: &checks}
		switch gate.(type) {
		case *plangate.CompletenessGate, *plangate.DesignCoverageGate, plangate.SeamGate:
			check.needsDependencyGraph = true
		}
		gates[i] = check
	}
	pipeline := pluginreview.NewPipeline("local", plangate.PlanDimensions, plangate.AdvisoryBudgetForInput(input), gates...)
	result, err := pipeline.Run(ctx, input)
	return result, checks, err
}

type planReviewCheck struct {
	pluginreview.Gate[plangate.PlanInput]
	checks               *[]pluginreview.StructuralCheck
	needsDependencyGraph bool
}

func (g planReviewCheck) Check(ctx context.Context, input plangate.PlanInput) ([]pluginreview.Finding, error) {
	findings, err := g.Gate.Check(ctx, input)
	var limitation string
	switch {
	case err != nil:
		limitation = "The plan check could not complete."
	case input.DependencyLookupFailed && g.needsDependencyGraph:
		limitation = "Dependency-based checks were incomplete because task dependencies could not be read."
	default:
		for _, finding := range findings {
			if finding.RuleID == string(plancontract.RuleCrossReleaseUnavailable) || finding.Category == plangate.WSJFOrderUnavailable {
				limitation = finding.Message
				break
			}
		}
	}
	*g.checks = append(*g.checks, pluginreview.StructuralCheck{Name: g.Name(), Completed: limitation == "", Error: limitation})
	return findings, err
}

func planStructuralReport(checks []pluginreview.StructuralCheck, disposition string) structuralReviewReport {
	summary := structuralPolicySummary("The release plan", disposition)
	report := newStructuralReviewReport(checks, planReviewLimitation, summary)
	if len(checks) == 0 {
		report.Summary = "No structural checks ran for this release plan."
		report.Limitations = append(report.Limitations, "No release plan was evaluated.")
	} else {
		report.Summary += " The release transition evaluates current readiness separately."
	}
	return report
}

func reviewOneTrainRelease(ctx context.Context, p *Plugin, rel model.Release) trainReviewEntry {
	entry := trainReviewEntry{
		ReleaseID: rel.ID,
		Name:      rel.Name,
		Status:    rel.Status,
	}

	input, _, err := plangate.LoadPlanInput(ctx, p.store, rel.ID)
	if err != nil {
		entry.Outcome = "ERROR"
		entry.Error = err.Error()
		entry.structuralReviewReport = planStructuralReport(nil, "")
		return entry
	}
	reviewResult, checks, err := runLocalPlanReviewPipeline(ctx, input)
	if err != nil {
		entry.Outcome = "ERROR"
		entry.Error = fmt.Sprintf("plan review pipeline failed: %v", err)
		entry.structuralReviewReport = planStructuralReport(checks, "")
		return entry
	}

	blocking, advisory := countTrainReviewFindings(reviewResult.Findings)
	outcome := strings.ToUpper(strings.TrimSpace(reviewResult.Disposition))
	entry.Outcome = outcome
	entry.CanTransition = outcome == pluginreview.DispositionApproved && blocking == 0
	entry.BlockingFindings = blocking
	entry.AdvisoryFindings = advisory
	entry.structuralReviewReport = planStructuralReport(checks, outcome)
	entry.setProvenance(provenance.NormalizeSource(reviewResult.Source, "plan_review"))
	return entry
}

func countTrainReviewFindings(findings []pluginreview.Finding) (blocking int, advisory int) {
	for _, finding := range findings {
		// Use the single shared plugin review blocking matrix so the train
		// summary cannot drift from "what blocks". The matrix treats
		// CRITICAL/HIGH severity OR ESCALATE/HUMAN_DECISION action_class as
		// blocking; everything else is advisory.
		if pluginreview.IsBlockingFinding(finding.Severity, finding.ActionClass) {
			blocking++
			continue
		}
		advisory++
	}
	return blocking, advisory
}
