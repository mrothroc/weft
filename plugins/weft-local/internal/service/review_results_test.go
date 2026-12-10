package service

import (
	"context"
	"encoding/json"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"wefthq.dev/weft/plugins/weft-local/internal/model"
	pluginreview "wefthq.dev/weft/plugins/weft-local/internal/review"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
	"wefthq.dev/weft/sdlc-contract/plangate"
)

// mockReviewResultStore is a test double for storage.ReviewResultStore
// used by the CacheResult parity tests. Only the methods
// exercised by these tests are populated; the rest panic when called.
type mockReviewResultStore struct {
	captured model.CreateReviewResult
	created  *model.ReviewResult
	createFn func(ctx context.Context, p model.CreateReviewResult) (*model.ReviewResult, error)
}

func (m *mockReviewResultStore) CreateReviewResult(ctx context.Context, p model.CreateReviewResult) (*model.ReviewResult, error) {
	m.captured = p
	if m.createFn != nil {
		return m.createFn(ctx, p)
	}
	// Default: echo back a ReviewResult populated from the params (the
	// fields the local SQLite store would persist — release_id +
	// source_sha. title/content/score/agent_name stay model-only).
	m.created = &model.ReviewResult{
		ID:           "rr-test",
		TaskID:       p.TaskID,
		ReleaseID:    p.ReleaseID,
		ReviewType:   p.ReviewType,
		Verdict:      p.Verdict,
		FindingsJSON: p.FindingsJSON,
		SourceSHA:    p.SourceSHA,
	}
	return m.created, nil
}

func (m *mockReviewResultStore) GetReviewResult(_ context.Context, _ string) (*model.ReviewResult, error) {
	panic("not used")
}

func (m *mockReviewResultStore) ListReviewResults(_ context.Context, _ storage.ReviewResultFilter) ([]model.ReviewResult, error) {
	panic("not used")
}

// GetLatestReviewResult satisfies the plugin ReviewResultStore
// interface (release-shipped gate stale-snapshot probe). Not exercised
// by these tests — the CacheResult contract under test does not call it.
func (m *mockReviewResultStore) GetLatestReviewResult(_ context.Context, _, _ string) (*model.ReviewResult, error) {
	panic("not used")
}

// TestCacheResult_PersistsFullEnvelope is the headline parity
// test: CacheResult must persist every field of the upstream
// ReviewCacheEnvelope plus all caller-provided options (release_id,
// source_sha, score, title, content, agent_name). This
// is the model-layer witness that the plugin-internal service is at
// parity with the host's CacheResult contract.
func TestCacheResult_PersistsFullEnvelope(t *testing.T) {
	store := &mockReviewResultStore{}
	svc := NewReviewResultService(store)
	ctx := context.Background()

	env := &ReviewCacheEnvelope{
		Status:   model.ReviewVerdictApproved,
		Findings: []pluginreview.Finding{{Severity: "info", Message: "all good"}},
	}
	result, err := svc.CacheResult(ctx, "task-1", model.ReviewTypeCode, "agent-claude",
		env,
		WithReviewResultReleaseID("rel-9"),
		WithReviewResultSourceSHA("sha-xyz"),
		WithReviewResultScore(0.85),
		WithReviewResultTitle("Custom Title"),
		WithReviewResultContent("Custom Content"),
	)
	if err != nil {
		t.Fatalf("CacheResult: %v", err)
	}

	// Captured CreateReviewResult params must carry every option.
	if store.captured.TaskID != "task-1" {
		t.Errorf("captured.TaskID = %q, want %q", store.captured.TaskID, "task-1")
	}
	if store.captured.ReleaseID != "rel-9" {
		t.Errorf("captured.ReleaseID = %q, want %q", store.captured.ReleaseID, "rel-9")
	}
	if store.captured.SourceSHA != "sha-xyz" {
		t.Errorf("captured.SourceSHA = %q, want %q", store.captured.SourceSHA, "sha-xyz")
	}
	if store.captured.Score != 0.85 {
		t.Errorf("captured.Score = %v, want 0.85", store.captured.Score)
	}
	if store.captured.Title != "Custom Title" {
		t.Errorf("captured.Title = %q, want %q", store.captured.Title, "Custom Title")
	}
	if store.captured.Content != "Custom Content" {
		t.Errorf("captured.Content = %q, want %q", store.captured.Content, "Custom Content")
	}
	if store.captured.AgentName != "agent-claude" {
		t.Errorf("captured.AgentName = %q, want %q", store.captured.AgentName, "agent-claude")
	}
	if store.captured.Verdict != model.ReviewVerdictApproved {
		t.Errorf("captured.Verdict = %q, want %q", store.captured.Verdict, model.ReviewVerdictApproved)
	}
	if store.captured.ReviewType != model.ReviewTypeCode {
		t.Errorf("captured.ReviewType = %q, want %q", store.captured.ReviewType, model.ReviewTypeCode)
	}

	// findings_json must be the JSON-marshaled findings list.
	var findings []pluginreview.Finding
	if err := json.Unmarshal([]byte(store.captured.FindingsJSON), &findings); err != nil {
		t.Fatalf("findings_json not valid JSON: %v", err)
	}
	if len(findings) != 1 || findings[0].Severity != "info" {
		t.Errorf("findings round-trip lost data: %+v", findings)
	}

	// Tags must be a JSON metadata blob carrying the cache metadata.
	if !strings.Contains(store.captured.Tags, "weft_review_result") {
		t.Errorf("Tags missing weft_review_result kind marker: %q", store.captured.Tags)
	}

	// Returned ReviewResult must reflect the model-only fields the
	// service populates post-store (Title/Content/Score/AgentName are
	// stripped by the local SQLite scan today but the service surfaces
	// what the caller wrote).
	if result.AgentName != "agent-claude" {
		t.Errorf("result.AgentName = %q, want %q", result.AgentName, "agent-claude")
	}
	if result.Title != "Custom Title" {
		t.Errorf("result.Title = %q, want %q", result.Title, "Custom Title")
	}
	if result.Content != "Custom Content" {
		t.Errorf("result.Content = %q, want %q", result.Content, "Custom Content")
	}
	if result.Score != 0.85 {
		t.Errorf("result.Score = %v, want 0.85", result.Score)
	}
	if result.ReleaseID != "rel-9" {
		t.Errorf("result.ReleaseID = %q, want %q", result.ReleaseID, "rel-9")
	}
	if result.SourceSHA != "sha-xyz" {
		t.Errorf("result.SourceSHA = %q, want %q", result.SourceSHA, "sha-xyz")
	}
}

// TestCacheResult_DefaultsTitleAndContent proves the defaulting
// helpers fire when the caller passes empty Title / Content options.
// Mirrors the host service's defaultReviewResultTitle /
// defaultReviewResultContent behavior so the plugin-internal cache
// row carries human-readable defaults instead of empty strings.
func TestCacheResult_DefaultsTitleAndContent(t *testing.T) {
	store := &mockReviewResultStore{}
	svc := NewReviewResultService(store)
	ctx := context.Background()

	env := &ReviewCacheEnvelope{Status: model.ReviewVerdictNeedsRevision}
	_, err := svc.CacheResult(ctx, "task-X", model.ReviewTypeDesign, "agent-1", env)
	if err != nil {
		t.Fatalf("CacheResult: %v", err)
	}

	// Default title format: "<Type> review: <entityID> (<verdict>)"
	wantTitle := "Design review: task-X (needs_revision)"
	if store.captured.Title != wantTitle {
		t.Errorf("default Title = %q, want %q", store.captured.Title, wantTitle)
	}

	// Default content is a JSON blob with status / score / findings.
	if !strings.Contains(store.captured.Content, `"status":"needs_revision"`) {
		t.Errorf("default Content missing status marker: %q", store.captured.Content)
	}
}

// TestCacheResult_EmptyAgentNameDefaultsToSystem proves the agent_name
// blank-falls-back-to-SystemAgentID contract. Mirrors the host service
// behavior so callers that don't have an agent identity yet (gate
// fallbacks, integration tests) get a consistent audit-trail marker
// instead of an empty string.
func TestCacheResult_EmptyAgentNameDefaultsToSystem(t *testing.T) {
	store := &mockReviewResultStore{}
	svc := NewReviewResultService(store)
	ctx := context.Background()

	env := &ReviewCacheEnvelope{Status: model.ReviewVerdictApproved}
	if _, err := svc.CacheResult(ctx, "task-1", model.ReviewTypeCode, "   ", env); err != nil {
		t.Fatalf("CacheResult: %v", err)
	}
	if store.captured.AgentName != model.SystemAgentID {
		t.Errorf("empty agentName should default to %q, got %q", model.SystemAgentID, store.captured.AgentName)
	}
}

// TestCacheResult_SnapshotsReleaseSourceSHA_OnCodeReview mirrors the
// host service test of the same name: when a release-scoped code review
// is cached with a non-empty source_sha, the service updates the
// release row so the release_shipped gate's stale-snapshot check
// has a comparand at deploy time.
func TestCacheResult_SnapshotsReleaseSourceSHA_OnCodeReview(t *testing.T) {
	store := &mockReviewResultStore{}
	var capturedID string
	var capturedSHA *string
	var updateCalls int
	releaseStore := &mockReleaseStore{
		updateFn: func(_ context.Context, id string, p model.UpdateRelease) (*model.Release, error) {
			updateCalls++
			capturedID = id
			capturedSHA = p.SourceSHA
			return &model.Release{ID: id}, nil
		},
	}
	svc := NewReviewResultService(store, WithReleaseStore(releaseStore))
	ctx := context.Background()

	env := &ReviewCacheEnvelope{Status: model.ReviewVerdictApproved}
	_, err := svc.CacheResult(ctx, "task-1", model.ReviewTypeCode, "agent", env,
		WithReviewResultReleaseID("rel-1"),
		WithReviewResultSourceSHA("sha-abc"),
	)
	if err != nil {
		t.Fatalf("CacheResult: %v", err)
	}

	if updateCalls != 1 {
		t.Fatalf("expected 1 UpdateRelease call, got %d", updateCalls)
	}
	if capturedID != "rel-1" {
		t.Errorf("UpdateRelease id = %q, want %q", capturedID, "rel-1")
	}
	if capturedSHA == nil || *capturedSHA != "sha-abc" {
		t.Errorf("UpdateRelease SourceSHA = %v, want pointer to 'sha-abc'", capturedSHA)
	}
}

// TestCacheResult_DoesNotSnapshotDesignReviewSourceSHA pins the
// design-vs-code scoping mirror of the host test: only code reviews
// drive the staleness check, so design reviews must NOT update
// release.source_sha (even if the caller mis-passes one via
// WithReviewResultSourceSHA — defensive scoping in
// snapshotReleaseSourceSHA prevents an off-by-domain bug).
func TestCacheResult_DoesNotSnapshotDesignReviewSourceSHA(t *testing.T) {
	store := &mockReviewResultStore{}
	updateCalls := 0
	releaseStore := &mockReleaseStore{
		updateFn: func(_ context.Context, _ string, _ model.UpdateRelease) (*model.Release, error) {
			updateCalls++
			return &model.Release{}, nil
		},
	}
	svc := NewReviewResultService(store, WithReleaseStore(releaseStore))
	ctx := context.Background()

	env := &ReviewCacheEnvelope{Status: model.ReviewVerdictApproved}
	_, err := svc.CacheResult(ctx, "task-1", model.ReviewTypeDesign, "agent", env,
		WithReviewResultReleaseID("rel-1"),
		WithReviewResultSourceSHA("sha-abc"),
	)
	if err != nil {
		t.Fatalf("CacheResult: %v", err)
	}
	if updateCalls != 0 {
		t.Errorf("design review must not call UpdateRelease, got %d calls", updateCalls)
	}
}

// TestCacheResult_PersistsEscalateVerdict proves the verdict='escalate'
// path lights up end-to-end through the service. With the schema
// migration that added the escalate verdict plus the model-layer
// ReviewVerdictEscalate constant, the service must accept and persist
// the escalated verdict without translation.
func TestCacheResult_PersistsEscalateVerdict(t *testing.T) {
	store := &mockReviewResultStore{}
	svc := NewReviewResultService(store)
	ctx := context.Background()

	env := &ReviewCacheEnvelope{Status: model.ReviewVerdictEscalate}
	if _, err := svc.CacheResult(ctx, "task-1", model.ReviewTypeCode, "agent", env); err != nil {
		t.Fatalf("CacheResult(verdict=escalate): %v", err)
	}
	if store.captured.Verdict != model.ReviewVerdictEscalate {
		t.Errorf("captured.Verdict = %q, want %q", store.captured.Verdict, model.ReviewVerdictEscalate)
	}
}

func TestPlanSeamFindingRoundTripsThroughReviewStorage(t *testing.T) {
	ctx := t.Context()
	root := t.TempDir()
	store, err := sqlite.New(filepath.Join(root, "reviews.db"), root, false)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	project, err := store.CreateProject(ctx, model.CreateProject{Name: "review storage"})
	if err != nil {
		t.Fatal(err)
	}
	release, err := store.CreateRelease(ctx, model.CreateRelease{ProjectID: project.ID, Name: "plan", Status: "planned"})
	if err != nil {
		t.Fatal(err)
	}
	task, err := store.CreateTask(ctx, model.CreateTask{ProjectID: project.ID, ReleaseID: release.ID, Title: "Review subject"})
	if err != nil {
		t.Fatal(err)
	}
	findings := []pluginreview.Finding{
		{
			RuleID: string(plangate.RuleUntrackedPrerequisite), Severity: "INFO", Category: "Dependencies",
			Message: "Task " + task.ID + " declares prerequisite 24 without a direct dependency edge.",
			TaskID:  "12", Source: "deterministic", Recommendation: new("Add the dependency edge."),
		},
		{Severity: "INFO", Category: "Review", Message: "Artifact note", Source: "artifact", Recommendation: new("")},
		{Severity: "INFO", Category: "Review", Message: "Context note", Source: "context", Recommendation: new("")},
	}
	svc := NewReviewResultService(store)
	row, err := svc.CacheResult(ctx, task.ID, model.ReviewTypePlan, "",
		&ReviewCacheEnvelope{Status: model.ReviewVerdictApproved, Findings: findings}, WithReviewResultReleaseID(release.ID))
	if err != nil {
		t.Fatal(err)
	}
	stored, err := svc.Get(ctx, row.ID)
	if err != nil {
		t.Fatal(err)
	}
	var restored []pluginreview.Finding
	if err := json.Unmarshal([]byte(stored.FindingsJSON), &restored); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(restored, findings) {
		t.Fatalf("stored findings = %+v, want %+v", restored, findings)
	}
	var wire []map[string]json.RawMessage
	if err := json.Unmarshal([]byte(stored.FindingsJSON), &wire); err != nil {
		t.Fatal(err)
	}
	for i, finding := range wire {
		if _, ok := finding["rule_id"]; ok != (i == 0) || finding["subject_task_ids"] != nil {
			t.Errorf("unexpected additive metadata on finding %d: %s", i, stored.FindingsJSON)
		}
	}
}
