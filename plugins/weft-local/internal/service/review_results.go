package service

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"reflect"
	"strings"
	"time"

	"wefthq.dev/weft/core/timefmt"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	pluginreview "wefthq.dev/weft/plugins/weft-local/internal/review"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

// ReviewResultService provides business logic for review result caching.
// Generic caching stamps reviewed_at; structural design recording preserves the entity.
type ReviewResultService struct {
	store        storage.ReviewResultStore
	designStore  storage.DesignStore
	releaseStore storage.ReleaseStore
	logger       *slog.Logger
}

// ReviewResultOption configures optional dependencies on ReviewResultService.
type ReviewResultOption func(*ReviewResultService)

// reviewResultCacheOptions carries the per-call metadata that the host
// service surfaces via WithReviewResult* options. Mirrors the host
// service so the plugin-internal CacheResult signature is at parity.
type reviewResultCacheOptions struct {
	title     string
	content   string
	score     float64
	releaseID string
	sourceSHA string
}

// ReviewResultCacheOption adds cache metadata that is not part of
// ReviewCacheEnvelope but is required by cloud review-result persistence.
// Mirrors the host service's ReviewResultCacheOption.
type ReviewResultCacheOption func(*reviewResultCacheOptions)

// WithReviewResultTitle sets the stored title for the cached review result.
func WithReviewResultTitle(title string) ReviewResultCacheOption {
	return func(o *reviewResultCacheOptions) {
		o.title = title
	}
}

// WithReviewResultContent sets the stored content for the cached review result.
func WithReviewResultContent(content string) ReviewResultCacheOption {
	return func(o *reviewResultCacheOptions) {
		o.content = content
	}
}

// WithReviewResultScore sets the gate score for the cached review result.
func WithReviewResultScore(score float64) ReviewResultCacheOption {
	return func(o *reviewResultCacheOptions) {
		o.score = score
	}
}

// WithReviewResultReleaseID sets the release scope for the cached review
// result. Required by the release_shipped gate so it can find
// release-scoped code-review evidence via a release_id-filtered lookup.
// Empty string leaves release_id NULL, preserving the legacy task-only
// behavior for callers that don't yet plumb release context (design
// reviews, ad-hoc code reviews).
func WithReviewResultReleaseID(releaseID string) ReviewResultCacheOption {
	return func(o *reviewResultCacheOptions) {
		o.releaseID = releaseID
	}
}

// WithReviewResultSourceSHA stamps the fingerprint of the bytes the
// reviewer analyzed onto the cached review. The release_shipped gate
// compares this against the release's current source_sha and emits a
// WARNING when they differ (stale-snapshot detection).
func WithReviewResultSourceSHA(sha string) ReviewResultCacheOption {
	return func(o *reviewResultCacheOptions) {
		o.sourceSHA = sha
	}
}

// WithDesignStore sets the design store for stamping reviewed_at on designs.
func WithDesignStore(ds storage.DesignStore) ReviewResultOption {
	return func(s *ReviewResultService) {
		s.designStore = normalizeReviewResultDependency(ds)
	}
}

// WithReleaseStore sets the release store for stamping reviewed_at on releases.
func WithReleaseStore(rs storage.ReleaseStore) ReviewResultOption {
	return func(s *ReviewResultService) {
		s.releaseStore = normalizeReviewResultDependency(rs)
	}
}

// normalizeReviewResultDependency treats typed nils as absent optional ports.
func normalizeReviewResultDependency[T any](store T) T {
	value := reflect.ValueOf(store)
	if value.IsValid() {
		switch value.Kind() {
		case reflect.Chan, reflect.Func, reflect.Interface, reflect.Map, reflect.Pointer, reflect.Slice:
			if value.IsNil() {
				var zero T
				return zero
			}
		}
	}
	return store
}

// NewReviewResultService creates a new ReviewResultService backed by the given store.
func NewReviewResultService(store storage.ReviewResultStore, opts ...ReviewResultOption) *ReviewResultService {
	store = normalizeReviewResultDependency(store)
	s := &ReviewResultService{store: store, logger: slog.Default()}
	for _, o := range opts {
		if o != nil {
			o(s)
		}
	}
	return s
}

// CacheResult stores a review response as a local review result.
// Called automatically after a successful review (design, code, plan).
// After caching, it stamps reviewed_at on the reviewed entity (design or
// release) so that callers don't need to do this individually.
//
// The signature accepts agentName + variadic ReviewResultCacheOption,
// mirroring the host service's CacheResult. The plugin-internal store
// persists release_id + source_sha alongside the legacy columns;
// title/content/score/agent_name/tags are populated on the returned
// ReviewResult but not persisted by the local SQLite store (matches host
// local-mode semantics — these fields round-trip through the cloud BFF
// wire envelope only).
//
// Task status transitions based on review verdicts are handled by the
// process Orchestrator's gate bindings, not by this service.
func (s *ReviewResultService) CacheResult(ctx context.Context, entityID, reviewType, agentName string, env *ReviewCacheEnvelope, opts ...ReviewResultCacheOption) (*model.ReviewResult, error) {
	findingsJSON, err := json.Marshal(pluginreview.WithFindingRecommendations(env.Findings))
	if err != nil {
		return nil, fmt.Errorf("marshaling findings: %w", err)
	}

	cacheOpts := reviewResultCacheOptions{}
	for _, opt := range opts {
		if opt != nil {
			opt(&cacheOpts)
		}
	}

	agentName = strings.TrimSpace(agentName)
	if agentName == "" {
		agentName = model.SystemAgentID
	}
	title := strings.TrimSpace(cacheOpts.title)
	if title == "" {
		title = defaultReviewResultTitle(entityID, reviewType, env.Status)
	}
	content := strings.TrimSpace(cacheOpts.content)
	if content == "" {
		content = defaultReviewResultContent(env, cacheOpts.score)
	}
	tags := reviewResultMetadataTags(title, content, reviewType, env.Status, string(findingsJSON), cacheOpts.score)

	result, err := s.store.CreateReviewResult(ctx, model.CreateReviewResult{
		TaskID:       entityID,
		ReleaseID:    cacheOpts.releaseID,
		ReviewType:   reviewType,
		Verdict:      env.Status,
		FindingsJSON: string(findingsJSON),
		AgentName:    agentName,
		Title:        title,
		Content:      content,
		Score:        cacheOpts.score,
		SourceSHA:    cacheOpts.sourceSHA,
		Tags:         tags,
	})
	if err != nil {
		return nil, err
	}

	// Stamp reviewed_at on the reviewed entity. Fail-safe: errors are logged
	// but never propagated — this is a best-effort side effect.
	s.stampReviewedAt(ctx, entityID, reviewType)

	// When a release-scoped code review lands, snapshot its source_sha
	// onto the release row so the release_shipped gate's stale-snapshot
	// check has a comparand at deploy time.
	// Best-effort: a failure here means the next deploy attempt will
	// see release.source_sha == "" and the stale-snapshot check
	// short-circuits to "no comparison possible" — documented degradation,
	// not a regression.
	s.snapshotReleaseSourceSHA(ctx, reviewType, cacheOpts.releaseID, cacheOpts.sourceSHA)

	// Populate the model-only fields on the returned result so callers
	// observe the full shape they cached, even though the local SQLite
	// store does not persist them. This matches the host service's
	// behavior — the cached row reflects what the caller wrote in.
	result.AgentName = agentName
	result.Title = title
	result.Content = content
	result.Score = cacheOpts.score

	return result, nil
}

// snapshotReleaseSourceSHA updates the release row's source_sha to
// the source_sha of the just-cached review. Scoped to code reviews
// with both release_id and source_sha populated — design reviews and
// task-only reviews don't drive the release's deploy-time staleness
// comparison, and an empty source_sha would clobber a previously-set
// fingerprint with no benefit.
//
// Fail-safe per the CacheResult contract: errors warn-and-drop.
func (s *ReviewResultService) snapshotReleaseSourceSHA(ctx context.Context, reviewType, releaseID, sourceSHA string) {
	if reviewType != model.ReviewTypeCode {
		return
	}
	if s.releaseStore == nil || strings.TrimSpace(releaseID) == "" || strings.TrimSpace(sourceSHA) == "" {
		return
	}
	if _, err := s.releaseStore.UpdateRelease(ctx, releaseID, model.UpdateRelease{SourceSHA: &sourceSHA}); err != nil {
		s.logger.Warn("failed to snapshot review source_sha onto release",
			"release_id", releaseID,
			"source_sha", sourceSHA,
			"error", err,
		)
	}
}

func defaultReviewResultTitle(entityID, reviewType, verdict string) string {
	label := strings.TrimSpace(reviewType)
	if label == "" {
		label = "review"
	}
	label = strings.ToUpper(label[:1]) + label[1:]
	verdict = strings.TrimSpace(verdict)
	if verdict == "" {
		verdict = "unknown"
	}
	return fmt.Sprintf("%s review: %s (%s)", label, entityID, verdict)
}

func defaultReviewResultContent(env *ReviewCacheEnvelope, score float64) string {
	payload := map[string]any{
		"status":   env.Status,
		"score":    score,
		"findings": env.Findings,
	}
	data, err := json.Marshal(payload)
	if err != nil {
		return fmt.Sprintf("status=%s score=%.2f findings=%d", env.Status, score, len(env.Findings))
	}
	return string(data)
}

func reviewResultMetadataTags(title, content, reviewType, verdict, findingsJSON string, score float64) string {
	payload := map[string]any{
		"kind":          "weft_review_result",
		"title":         title,
		"content":       content,
		"review_type":   reviewType,
		"verdict":       verdict,
		"findings_json": findingsJSON,
		"score":         score,
	}
	data, err := json.Marshal(payload)
	if err != nil {
		return ""
	}
	return string(data)
}

// stampReviewedAt updates the reviewed_at timestamp on the entity that was reviewed.
// For design reviews, the entityID is a task ID (design is looked up by task).
// For plan reviews, the entityID is a release ID.
// For code reviews, there is no persistent entity to stamp.
func (s *ReviewResultService) stampReviewedAt(ctx context.Context, entityID, reviewType string) {
	now := time.Now().UTC()

	switch reviewType {
	case model.ReviewTypeDesign:
		if s.designStore == nil {
			return
		}
		d, err := s.designStore.GetDesignByTaskID(ctx, entityID)
		if err != nil {
			s.logger.Warn("failed to look up design for reviewed_at stamp",
				"task_id", entityID, "error", err)
			return
		}
		if _, err := s.designStore.UpdateDesign(ctx, d.ID, model.UpdateDesign{ReviewedAt: &now}); err != nil {
			s.logger.Warn("failed to stamp reviewed_at on design",
				"design_id", d.ID, "error", err)
		}

	case model.ReviewTypePlan:
		if s.releaseStore == nil {
			return
		}
		if _, err := s.releaseStore.UpdateRelease(ctx, entityID, model.UpdateRelease{ReviewedAt: &now}); err != nil {
			s.logger.Warn("failed to stamp reviewed_at on release",
				"release_id", entityID, "error", err)
		}

	case model.ReviewTypeCode:
		// Code reviews are ephemeral — no persistent entity to stamp.
	}
}

// Get retrieves a review result by ID. Works offline (local storage only).
func (s *ReviewResultService) Get(ctx context.Context, id string) (*model.ReviewResult, error) {
	return s.store.GetReviewResult(ctx, id)
}

// ListByTask returns cached review results for a given task ID.
// Works offline (local storage only).
func (s *ReviewResultService) ListByTask(ctx context.Context, taskID string) ([]model.ReviewResult, error) {
	return s.store.ListReviewResults(ctx, storage.ReviewResultFilter{TaskID: taskID})
}

// List returns review results matching the given filter.
// Works offline (local storage only).
func (s *ReviewResultService) List(ctx context.Context, filter storage.ReviewResultFilter) ([]model.ReviewResult, error) {
	return s.store.ListReviewResults(ctx, filter)
}

// StructuralDesignReceipt binds a structural run to the exact stored design snapshot.
type StructuralDesignReceipt = pluginreview.StructuralDesignReceipt

// RecordStructuralDesignReview records evidence without stamping or mutating the design or task.
func (s *ReviewResultService) RecordStructuralDesignReview(ctx context.Context, design *model.Design, r *pluginreview.StructuralDesignReviewResult) (*model.ReviewResult, error) {
	if s == nil || s.store == nil {
		return nil, fmt.Errorf("structural review result store is required")
	}
	if design == nil || r == nil {
		return nil, fmt.Errorf("design snapshot and structural result are required")
	}
	if strings.TrimSpace(design.ID) == "" {
		return nil, fmt.Errorf("design.ID is required: %w", model.ErrInvalid)
	}
	if strings.TrimSpace(design.TaskID) == "" {
		return nil, fmt.Errorf("design.TaskID is required: %w", model.ErrInvalid)
	}
	cr, err := r.ToCoreResult("design_review")
	if err != nil {
		return nil, err
	}
	if _, err = pluginreview.StructuralDesignReviewFromCore(cr); err != nil {
		return nil, err
	}
	receipt := StructuralDesignReceipt{Kind: "design_structural_review", Version: 1, DesignID: design.ID, DesignUpdatedAt: timefmt.Format(design.UpdatedAt), ContentSHA: pluginreview.DesignContentSHA(design.Content), StructuralDesignReviewResult: r}
	evidence, err := json.Marshal(receipt)
	if err != nil {
		return nil, err
	}
	findings := r.Findings
	if findings == nil {
		findings = []pluginreview.Finding{}
	}
	raw, err := json.Marshal(findings)
	if err != nil {
		return nil, err
	}
	return s.store.CreateReviewResult(ctx, model.CreateReviewResult{TaskID: design.TaskID, ReviewType: model.ReviewTypeDesign, Verdict: r.Status(), FindingsJSON: string(raw), EvidenceJSON: string(evidence)})
}
