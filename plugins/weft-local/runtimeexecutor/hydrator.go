package runtimeexecutor

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"

	coreexec "wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/internal/daemon"
	"wefthq.dev/weft/internal/executor"
	"wefthq.dev/weft/plugins/weft-local/internal/designapproval"
	"wefthq.dev/weft/plugins/weft-local/internal/executorprompt"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	pluginreview "wefthq.dev/weft/plugins/weft-local/internal/review"
	"wefthq.dev/weft/plugins/weft-local/internal/verification"
	"wefthq.dev/weft/plugins/weft-local/storage"
)

type sdlcStore interface {
	GetTask(ctx context.Context, id string) (*model.Task, error)
	GetProject(ctx context.Context, id string) (*model.Project, error)
	GetRelease(ctx context.Context, id string) (*model.Release, error)
	GetDesignByTaskID(ctx context.Context, taskID string) (*model.Design, error)
	ListTaskDependencies(ctx context.Context, filter storage.TaskDependencyFilter) ([]model.TaskDependency, error)
	ListReviewResults(ctx context.Context, filter storage.ReviewResultFilter) ([]model.ReviewResult, error)
}

// The concrete plugin store satisfies the narrow hydration read surface.
var _ sdlcStore = (storage.Store)(nil)

type SDLCHydrator struct {
	store    sdlcStore
	renderer *executorprompt.Renderer
}

// NewHydrator adapts weft-local storage into the generic executor hydration
// contract. It accepts the narrow sdlcStore read surface (satisfied by the
// concrete plugin store, storage.Store) rather than the former FullStore
// mega-interface.
func NewHydrator(store sdlcStore) executor.Hydrator {
	return &SDLCHydrator{store: store, renderer: executorprompt.New()}
}

func (h *SDLCHydrator) Hydrate(ctx context.Context, contextMap map[string]any) (*executor.Quest, error) {
	taskID, _ := contextMap["task_id"].(string)
	if taskID == "" {
		if metadata, _ := contextMap["work_item_metadata"].(map[string]string); metadata != nil {
			taskID = metadata["task_id"]
		}
	}
	if taskID == "" {
		return nil, fmt.Errorf("weft-local hydrator: task_id required in context map")
	}

	if _, captured := contextMap["work_item_payload"]; captured {
		quest, err := daemon.NewQuestPayloadHydrator().Hydrate(ctx, contextMap)
		if err != nil {
			return nil, err
		}
		if quest.Task.ID != taskID {
			return nil, fmt.Errorf("scheduler payload does not match selected task")
		}
		return quest, nil
	}

	task, _ := ctx.Value(preclaimTaskKey{}).(*model.Task)
	var err error
	if task == nil {
		task, err = h.store.GetTask(ctx, taskID)
	} else if task.ID != taskID {
		return nil, fmt.Errorf("preclaim task does not match hydration")
	}
	if err != nil {
		return nil, fmt.Errorf("hydrating task %s: %w", taskID, err)
	}

	extra := make(map[string]any)
	for k, v := range contextMap {
		if !neutralHydrationKey(k) {
			extra[k] = v
		}
	}

	quest := &executor.Quest{
		Task: executor.TaskIdentity{
			ID:          task.ID,
			Title:       task.Title,
			Description: task.Description,
			Status:      string(task.Status),
			Priority:    task.Priority,
		},
		Context: executor.ExecutionContext{
			Extra: extra,
		},
		AgentGuide: AgentGuide,
	}
	if task.AcceptanceCriteria != "" {
		quest.Context.Extra[WeftLocalAcceptanceCriteriaKey] = task.AcceptanceCriteria
	}
	// Verification carries neutral commands extracted from SDLC acceptance
	// criteria. This completes the previously-dead quest.Verification
	// population; host prompt builders render these as the neutral
	// "## Verification Commands" section.
	//
	// ParseSteps distinguishes three states. State 1 (no criteria) is silent;
	// state 2 (steps found) populates Verification, also silently. State 3 —
	// non-empty criteria that yielded zero steps — must not be mistaken for
	// state 1: hydration still succeeds and Verification stays empty, but the
	// misunderstanding is logged, because silently rendering no verification
	// commands for criteria we did not understand is the defect this guards.
	//
	// ParseSteps' only error today is ErrNoCriteriaParsed. Any error is
	// logged rather than dropped, so a future error path added there surfaces
	// here as a warning instead of reading as state 1.
	steps, verr := verification.ParseSteps(task.AcceptanceCriteria)
	if verr != nil {
		slog.Warn("acceptance criteria present, zero verification steps parsed",
			"task_id", task.ID, "error", verr)
	} else {
		quest.Verification = steps
	}

	if task.ProjectID != "" {
		project, err := h.store.GetProject(ctx, task.ProjectID)
		if err != nil && !isNotFoundError(err) {
			return nil, fmt.Errorf("hydrating project for task %s: %w", taskID, err)
		}
		if err == nil {
			quest.Context.Extra[WeftLocalProjectKey] = ProjectContext{
				Name:        project.Name,
				Description: project.Description,
			}
		}
	}

	if task.ReleaseID != "" {
		release, err := h.store.GetRelease(ctx, task.ReleaseID)
		if err != nil && !isNotFoundError(err) {
			return nil, fmt.Errorf("hydrating release for task %s: %w", taskID, err)
		}
		if err == nil {
			quest.Context.Extra[WeftLocalReleaseKey] = ReleaseContext{
				Name:        release.Name,
				Description: release.Description,
				Status:      release.Status,
			}
		}
	}

	complexitySignal := 0
	// Acceptance-criteria item count: a plugin-owned length signal, deliberately
	// NOT placed in quest.Verification. Verification is rendered into the
	// executor prompt as prose and counted by the host router; AC items are not
	// verification commands, so putting free text there would change what the
	// model is told without measuring what it is given. ADR 0016 governs here:
	// weft must not invent an AC key space — this measures a length only.
	complexitySignal += acItemsComplexity(countAcceptanceItems(task.AcceptanceCriteria))
	design, err := h.store.GetDesignByTaskID(ctx, taskID)
	if err == nil && design == nil {
		err = errors.New("empty design lookup result")
	}
	if err != nil && !isNotFoundError(err) {
		return nil, coreexec.ArtifactFailure("ARTIFACT_READ_FAILED", fmt.Errorf("hydrating design for task %s: %w", taskID, err))
	}
	input := coreexec.StageInput{Stage: "in_progress", Action: "implement", SourceHandler: "design.store_review", SupersededExtraKey: WeftLocalDesignKey}
	if err == nil && design.Status == string(model.DesignStatusApproved) {
		input.StoredRef = design.ID
		input.Revision = designapproval.ArtifactRevision(design)
	}
	extra[coreexec.StageInputKey] = input
	delete(extra, WeftLocalDesignKey)
	if err == nil {
		if input.StoredRef == "" || len(design.Content) <= coreexec.MaxArtifactBytes {
			quest.Context.Extra[WeftLocalDesignKey] = DesignContext{
				Content:        design.Content,
				ReviewFeedback: h.latestDesignReviewFeedback(ctx, taskID),
			}
		}
		complexitySignal += 2
	}
	if task.Status == model.TaskStatusNeedsDesign {
		complexitySignal++
	}

	deps, err := h.store.ListTaskDependencies(ctx, storage.TaskDependencyFilter{TaskID: taskID})
	if err != nil {
		return nil, fmt.Errorf("hydrating dependencies for task %s: %w", taskID, err)
	}
	depContext := make(Dependencies, 0, len(deps))
	for _, dep := range deps {
		depTask, err := h.store.GetTask(ctx, dep.DependsOnTaskID)
		if err != nil {
			continue
		}
		depContext = append(depContext, DependencyInfo{
			TaskID: depTask.ID,
			Title:  depTask.Title,
			Status: string(depTask.Status),
		})
	}
	if len(depContext) > 0 {
		quest.Context.Extra[WeftLocalDependenciesKey] = depContext
	}

	quest.Context.Extra[WeftComplexitySignalKey] = complexitySignal

	renderer := h.renderer
	if renderer == nil {
		renderer = executorprompt.New()
	}
	// RenderedSections carries the SDLC prompt blocks the host no longer
	// renders itself.
	quest.RenderedSections = renderer.RenderSections(task.AcceptanceCriteria)

	return quest, nil
}

// latestDesignReviewFeedback renders the newest design review result's findings
// for the task as the feedback a revising agent must address. It deliberately
// mirrors the designs get_by_task reader (addLatestDesignReviewResult in the
// weft-local handlers): ListReviewResults with the task_id and
// review_type=design filters, newest first, decoding FindingsJSON into the
// canonical pluginreview.Finding shape. Reading the same query keeps the prompt
// context and the get_by_task response from disagreeing about the source of
// review feedback. A read or decode failure is logged and treated as "no
// feedback": a missing advisory block must not fail the whole hydration.
func (h *SDLCHydrator) latestDesignReviewFeedback(ctx context.Context, taskID string) string {
	results, err := h.store.ListReviewResults(ctx, storage.ReviewResultFilter{
		TaskID:     taskID,
		ReviewType: model.ReviewTypeDesign,
		Limit:      1,
	})
	if err != nil {
		slog.Warn("hydrating design review feedback: listing review results failed",
			"task_id", taskID, "error", err)
		return ""
	}
	if len(results) == 0 {
		return ""
	}
	var findings []pluginreview.Finding
	if strings.TrimSpace(results[0].FindingsJSON) != "" {
		if err := json.Unmarshal([]byte(results[0].FindingsJSON), &findings); err != nil {
			slog.Warn("hydrating design review feedback: decoding findings failed",
				"task_id", taskID, "review_result_id", results[0].ID, "error", err)
			return ""
		}
	}
	return renderDesignReviewFeedback(findings)
}

// renderDesignReviewFeedback formats review findings as markdown bullets for the
// design context. Findings without a message carry no actionable feedback and
// are skipped; the result is empty when nothing actionable remains, which lets
// DesignContext.String omit the section entirely.
func renderDesignReviewFeedback(findings []pluginreview.Finding) string {
	var b strings.Builder
	for _, f := range findings {
		message := strings.TrimSpace(f.Message)
		if message == "" {
			continue
		}
		fmt.Fprintf(&b, "- %s", message)
		if severity := strings.TrimSpace(f.Severity); severity != "" {
			fmt.Fprintf(&b, " [%s]", severity)
		}
		b.WriteString("\n")
		if recommendation := strings.TrimSpace(f.RecommendationText()); recommendation != "" {
			fmt.Fprintf(&b, "  - Recommendation: %s\n", recommendation)
		}
	}
	return strings.TrimRight(b.String(), "\n")
}

func neutralHydrationKey(key string) bool {
	switch key {
	case "task_id", "task_title", "task_description", "acceptance_criteria", "task_status", "task_priority", "knowledge", "verification":
		return true
	default:
		return false
	}
}

func isNotFoundError(err error) bool {
	return errors.Is(err, model.ErrNotFound)
}

var _ executor.Hydrator = (*SDLCHydrator)(nil)

type preclaimTaskKey struct{}

// WithPreclaimTask supplies a provider-fenced read view after the selection
// writer has completed. It grants no mutation authority.
func WithPreclaimTask(ctx context.Context, task *model.Task) context.Context {
	return context.WithValue(ctx, preclaimTaskKey{}, task)
}
