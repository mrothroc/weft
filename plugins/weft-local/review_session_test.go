package weftlocal

import (
	"context"
	"encoding/json"
	"testing"
)

// --- Pure envelope helpers -------------------------------------------------

func TestWrapAsyncReview_PreservesResultAndAddsSessionFields(t *testing.T) {
	result := map[string]any{
		"passed":      true,
		"disposition": "APPROVED",
		"findings":    []any{},
	}
	env := wrapAsyncReview("plan_review", result)

	// Original review fields are preserved.
	if env["passed"] != true || env["disposition"] != "APPROVED" {
		t.Fatalf("wrapAsyncReview dropped review fields: %+v", env)
	}
	// Session fields are additive.
	if sid, _ := env["session_id"].(string); sid == "" {
		t.Errorf("wrapAsyncReview did not set a non-empty session_id: %+v", env)
	}
	if env["done"] != true {
		t.Errorf("wrapAsyncReview done = %v, want true", env["done"])
	}
	if env["state"] != "completed" {
		t.Errorf("wrapAsyncReview state = %v, want completed", env["state"])
	}
	if env["gate_name"] != "plan_review" {
		t.Errorf("wrapAsyncReview gate_name = %v, want plan_review", env["gate_name"])
	}

	// Distinct calls mint distinct session IDs.
	if wrapAsyncReview("plan_review", result)["session_id"] == env["session_id"] {
		t.Error("wrapAsyncReview reused a session_id across calls")
	}
}

func TestLocalReviewStatus_TerminalEnvelope(t *testing.T) {
	st := localReviewStatus("sess-1", 3)
	if st["session_id"] != "sess-1" {
		t.Errorf("session_id = %v, want sess-1", st["session_id"])
	}
	if st["done"] != true {
		t.Errorf("done = %v, want true", st["done"])
	}
	if st["state"] != "completed" {
		t.Errorf("state = %v, want completed", st["state"])
	}
	if st["cursor"] != 3 {
		t.Errorf("cursor = %v, want 3", st["cursor"])
	}
	if _, ok := st["messages"].([]string); !ok {
		t.Errorf("messages should be a string slice, got %T", st["messages"])
	}
	// Negative cursor clamps to zero.
	if got := localReviewStatus("sess-2", -5)["cursor"]; got != 0 {
		t.Errorf("negative cursor = %v, want 0", got)
	}
}

// --- Handler integration ---------------------------------------------------

// seedReleaseForAsync creates a project + release in the plugin store and
// returns the release ID.
func seedReleaseForAsync(t *testing.T, p *Plugin, ctx context.Context) string {
	t.Helper()
	res, err := p.HandleRequest(ctx, "projects", mustMarshal(t, map[string]any{
		"action": "create",
		"name":   "async-proj",
	}))
	if err != nil {
		t.Fatalf("create project: %v", err)
	}
	var proj struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(res, &proj); err != nil || proj.ID == "" {
		t.Fatalf("unmarshal project (%s): %v", res, err)
	}
	res, err = p.HandleRequest(ctx, "releases", mustMarshal(t, map[string]any{
		"action":     "create",
		"project_id": proj.ID,
		"name":       "async-rel",
	}))
	if err != nil {
		t.Fatalf("create release: %v", err)
	}
	var rel struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(res, &rel); err != nil || rel.ID == "" {
		t.Fatalf("unmarshal release (%s): %v", res, err)
	}
	return rel.ID
}

func decodeMap(t *testing.T, raw json.RawMessage) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatalf("unmarshal response (%s): %v", raw, err)
	}
	return m
}

func TestReleasesReviewAsync_ReturnsSessionEnvelope(t *testing.T) {
	p := testPlugin(t)
	ctx := context.Background()
	releaseID := seedReleaseForAsync(t, p, ctx)

	res, err := p.HandleRequest(ctx, "releases", mustMarshal(t, map[string]any{
		"action":     "review",
		"release_id": releaseID,
		"async":      true,
	}))
	if err != nil {
		t.Fatalf("releases review --async: %v", err)
	}
	env := decodeMap(t, res)
	if sid, _ := env["session_id"].(string); sid == "" {
		t.Errorf("async review missing session_id: %+v", env)
	}
	if env["done"] != true {
		t.Errorf("async review done = %v, want true", env["done"])
	}
	if env["state"] != "completed" {
		t.Errorf("async review state = %v, want completed", env["state"])
	}
	// The synchronous review payload is still present under the envelope.
	if _, ok := env["passed"]; !ok {
		t.Errorf("async review dropped the synchronous result fields: %+v", env)
	}

	// The synchronous form (no async) carries no session envelope.
	res, err = p.HandleRequest(ctx, "releases", mustMarshal(t, map[string]any{
		"action":     "review",
		"release_id": releaseID,
	}))
	if err != nil {
		t.Fatalf("releases review (sync): %v", err)
	}
	if _, ok := decodeMap(t, res)["session_id"]; ok {
		t.Error("synchronous review unexpectedly emitted a session_id")
	}
}

func TestReleasesReviewStatus_ReturnsTerminalEnvelope(t *testing.T) {
	p := testPlugin(t)
	ctx := context.Background()
	res, err := p.HandleRequest(ctx, "releases", mustMarshal(t, map[string]any{
		"action":     "review_status",
		"session_id": "sess-releases",
		"cursor":     0,
	}))
	if err != nil {
		t.Fatalf("releases review_status: %v", err)
	}
	env := decodeMap(t, res)
	if env["session_id"] != "sess-releases" || env["done"] != true {
		t.Errorf("review_status envelope = %+v", env)
	}
}

func TestCodeStatus_ReturnsTerminalEnvelope(t *testing.T) {
	p := testPlugin(t)
	ctx := context.Background()
	res, err := p.HandleRequest(ctx, "code", mustMarshal(t, map[string]any{
		"action":     "status",
		"session_id": "sess-code",
	}))
	if err != nil {
		t.Fatalf("code status: %v", err)
	}
	env := decodeMap(t, res)
	if env["session_id"] != "sess-code" || env["done"] != true {
		t.Errorf("code status envelope = %+v", env)
	}
}

func TestDesignsStatus_SessionOnly_ReturnsTerminalEnvelope(t *testing.T) {
	p := testPlugin(t)
	ctx := context.Background()
	res, err := p.HandleRequest(ctx, "designs", mustMarshal(t, map[string]any{
		"action":     "status",
		"session_id": "sess-design",
	}))
	if err != nil {
		t.Fatalf("designs status (session-only): %v", err)
	}
	env := decodeMap(t, res)
	if env["session_id"] != "sess-design" || env["done"] != true {
		t.Errorf("designs status envelope = %+v", env)
	}
}
