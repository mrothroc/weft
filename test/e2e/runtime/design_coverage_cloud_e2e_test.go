package runtime

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
	"wefthq.dev/weft/test/e2e/internal/e2eutil"
)

// TestE2EPlanReviewDesignCoverage exercises the full MCP stack (binary + JSON-RPC)
// with a mocked cloud review service that returns known accept/autofix/escalate
// classifications for three tasks in the same release.
//
// Verifies:
//   - Accept tasks produce no design coverage findings
//   - Autofix tasks are auto-transitioned to needs_design with KB citation
//   - Escalate tasks have questions surfaced in the review output
func TestE2EPlanReviewDesignCoverage(t *testing.T) {
	t.Skip("cloud design coverage review is now delivered via a review plugin; this test exercises removed cloud/review and RSP code paths")
	// We need the task IDs to be returned by the mock. Since they are generated
	// by the database, we capture them after creation and configure the mock
	// to use a channel-based approach: the mock reads the classifications
	// dynamically once the tasks are created.
	var mu sync.Mutex
	var classifications []map[string]any

	// Mock BFF server handles:
	//   POST /api/v1/reviews/design-coverage -> returns classifications
	//   POST /review/sessions -> creates RSP session
	//   GET  /review/sessions/{id}/stream -> SSE stream with plan review
	mockBFF := e2eutil.NewTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/reviews/design-coverage":
			mu.Lock()
			cls := classifications
			mu.Unlock()

			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"classifications": cls,
			})

		case r.Method == http.MethodPost && r.URL.Path == "/review/sessions":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]string{
				"session_id": "e2e-cloud-dc-sess",
			})

		case r.Method == http.MethodGet && r.URL.Path == "/review/sessions/e2e-cloud-dc-sess/stream":
			w.Header().Set("Content-Type", "text/event-stream")
			w.Header().Set("Cache-Control", "no-cache")
			flusher, ok := w.(http.Flusher)
			if !ok {
				t.Error("response writer does not support flushing")
				return
			}

			reviewMarkdown := "## Plan Review: approved\n\n" +
				"### Dimension Scores\n\n" +
				"| Dimension | Score | Findings | Recommendations |\n" +
				"|-----------|-------|----------|------------------|\n" +
				"| Feasibility | 8 | Good | None |\n"

			completion, _ := json.Marshal(map[string]string{
				"session_id": "e2e-cloud-dc-sess",
				"status":     "completed",
				"result":     reviewMarkdown,
			})
			if _, err := fmt.Fprintf(w, "event: connected\ndata: {}\n\n"); err != nil {
				t.Errorf("write SSE event: %v", err)
				return
			}
			flusher.Flush()
			if _, err := fmt.Fprintf(w, "event: completed\ndata: %s\n\n", completion); err != nil {
				t.Errorf("write SSE event: %v", err)
				return
			}
			flusher.Flush()

		// Auth endpoints that the binary may call during token seeding.
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/auth/code-exchange":
			w.WriteHeader(http.StatusNotFound)

		default:
			// Silently handle unknown endpoints (logging, health checks, etc.)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer mockBFF.Close()

	// Prepare test directory with .weft for session isolation.
	tmpDir := t.TempDir()
	db := filepath.Join(tmpDir, "test.db")
	weftDir := filepath.Join(tmpDir, ".weft")
	if err := os.MkdirAll(weftDir, 0o755); err != nil {
		t.Fatal(err)
	}

	// Create a test JWT for auth seeding.
	token := e2eutil.MakeE2EJWT(t, "cloud-dc@example.com", time.Now().Add(time.Hour))

	// Start MCP with WEFT_API_URL and WEFT_AUTH_TOKEN to enable cloud features.
	s := e2eutil.StartMCPWithEnv(t, db, tmpDir,
		"WEFT_API_URL="+mockBFF.URL,
		"WEFT_AUTH_TOKEN="+token,
	)

	// --- Setup: create project and release ---

	projRaw := s.CallTool("projects", map[string]any{
		"action": "create",
		"name":   "Cloud Design Coverage E2E",
	})
	proj := e2eutil.ToolObject(t, projRaw)
	projectID := e2eutil.StringField(t, proj, "id")

	relRaw := s.CallTool("releases", map[string]any{
		"action":     "create",
		"project_id": projectID,
		"name":       "v-cloud-dc",
	})
	rel := e2eutil.ToolObject(t, relRaw)
	releaseID := e2eutil.StringField(t, rel, "id")

	// --- Create three tasks: one for each classification ---

	// Task 1: will be classified as "accept" (simple, no design needed)
	acceptTaskRaw := s.CallTool("tasks", map[string]any{
		"action":              "create",
		"project_id":          projectID,
		"release_id":          releaseID,
		"name":                "Update README badges",
		"description":         "Add CI badge to README",
		"acceptance_criteria": "Badge renders correctly",
		"priority":            "low",
	})
	acceptTask := e2eutil.ToolObject(t, acceptTaskRaw)
	acceptTaskID := e2eutil.StringField(t, acceptTask, "id")

	// Task 2: will be classified as "autofix" (design covered by existing KB decision)
	autofixTaskRaw := s.CallTool("tasks", map[string]any{
		"action":              "create",
		"project_id":          projectID,
		"release_id":          releaseID,
		"name":                "Migrate database schema",
		"description":         "Migrate DB from v1 to v2 format",
		"acceptance_criteria": "All data migrated without loss",
		"priority":            "high",
	})
	autofixTask := e2eutil.ToolObject(t, autofixTaskRaw)
	autofixTaskID := e2eutil.StringField(t, autofixTask, "id")

	// Task 3: will be classified as "escalate" (needs human design input)
	escalateTaskRaw := s.CallTool("tasks", map[string]any{
		"action":              "create",
		"project_id":          projectID,
		"release_id":          releaseID,
		"name":                "Implement session caching layer",
		"description":         "Add distributed cache for user sessions",
		"acceptance_criteria": "Cache hit rate > 90%",
		"priority":            "critical",
	})
	escalateTask := e2eutil.ToolObject(t, escalateTaskRaw)
	escalateTaskID := e2eutil.StringField(t, escalateTask, "id")

	// --- Configure mock classifications now that we have task IDs ---

	mu.Lock()
	classifications = []map[string]any{
		{
			"task_id":        acceptTaskID,
			"classification": "accept",
			"reasoning":      "Simple documentation task, no design needed",
		},
		{
			"task_id":              autofixTaskID,
			"classification":       "autofix",
			"reasoning":            "Matches existing migration pattern in KB",
			"citation_decision_id": "kb-decision-42",
		},
		{
			"task_id":          escalateTaskID,
			"classification":   "escalate",
			"reasoning":        "No existing KB decision covers caching technology selection",
			"question":         "Should we use Redis or Memcached for the session cache?",
			"question_context": "This task introduces a session caching layer but no KB decision exists for cache technology selection. The choice affects latency, cost, and operational complexity.",
		},
	}
	mu.Unlock()

	// --- Run plan review ---

	reviewRaw := s.CallTool("releases", map[string]any{
		"action": "review",
		"id":     releaseID,
	})
	resp := e2eutil.ToolObject(t, reviewRaw)

	// --- Assertion 1: Source should be "local+cloud" (Mode 2 with cloud gates) ---

	if resp["source"] != "local+cloud" {
		t.Errorf("source = %v, want local+cloud", resp["source"])
	}

	// --- Assertion 2: Accept task should have no design coverage findings ---

	findings, ok := resp["findings"].([]any)
	if !ok {
		t.Fatalf("findings should be an array, got: %T", resp["findings"])
	}

	for _, f := range findings {
		finding, ok := f.(map[string]any)
		if !ok {
			t.Fatalf("findings item is not an object (got %T) in response: %v", f, resp)
		}
		if finding["category"] == "Design Coverage" {
			msg, _ := finding["message"].(string)
			if strings.Contains(msg, acceptTaskID) || strings.Contains(msg, "Update README badges") {
				t.Errorf("accept task should NOT have a Design Coverage finding, but found: %v", finding)
			}
		}
	}

	// --- Assertion 3: Autofix task should be transitioned to needs_design ---

	autofixGetRaw := s.CallTool("tasks", map[string]any{
		"action": "get",
		"id":     autofixTaskID,
	})
	autofixUpdated := e2eutil.ToolObject(t, autofixGetRaw)

	if autofixUpdated["status"] != "needs_design" {
		t.Errorf("autofix task status = %v, want needs_design", autofixUpdated["status"])
	}

	// --- Assertion 4: Autofix finding should have KB citation ---

	foundAutofixFinding := false
	for _, f := range findings {
		finding, ok := f.(map[string]any)
		if !ok {
			t.Fatalf("findings item is not an object (got %T) in response: %v", f, resp)
		}
		if finding["category"] == "Design Coverage" {
			msg, _ := finding["message"].(string)
			rec, _ := finding["recommendation"].(string)
			if strings.Contains(msg, autofixTaskID) || strings.Contains(msg, "auto-covered") {
				foundAutofixFinding = true
				if !strings.Contains(rec, "kb-decision-42") {
					t.Errorf("autofix finding recommendation should contain KB decision ID 'kb-decision-42', got: %q", rec)
				}
			}
		}
	}
	if !foundAutofixFinding {
		t.Errorf("expected an autofix Design Coverage finding (MEDIUM severity), got findings: %v", findings)
	}

	// --- Assertion 5: Escalate task should have questions surfaced in escalations ---

	rawEscalations, ok := resp["escalations"]
	if !ok {
		t.Fatal("response missing 'escalations' field -- escalate classification not surfaced")
	}
	escalations, ok := rawEscalations.([]any)
	if !ok {
		t.Fatalf("escalations is not an array: %T", rawEscalations)
	}
	if len(escalations) == 0 {
		t.Fatal("expected at least one escalation entry")
	}

	foundEscalation := false
	for _, e := range escalations {
		esc, ok := e.(map[string]any)
		if !ok {
			continue
		}
		question, _ := esc["question"].(string)
		ctx, _ := esc["context"].(string)
		hint, _ := esc["hint"].(string)

		if strings.Contains(question, "Redis or Memcached") {
			foundEscalation = true

			// Verify context is surfaced.
			if !strings.Contains(ctx, "session caching layer") {
				t.Errorf("escalation context should contain 'session caching layer', got: %q", ctx)
			}

			// Verify KB recording hint is present.
			if !strings.Contains(hint, "knowledge action=decide") {
				t.Errorf("escalation hint should contain 'knowledge action=decide', got: %q", hint)
			}
			if !strings.Contains(hint, "type=process") {
				t.Errorf("escalation hint should contain 'type=process', got: %q", hint)
			}
		}
	}
	if !foundEscalation {
		t.Errorf("expected escalation with question about 'Redis or Memcached', got: %v", escalations)
	}

	// --- Assertion 6: Escalate task should NOT be auto-transitioned (only autofix does that) ---

	escalateGetRaw := s.CallTool("tasks", map[string]any{
		"action": "get",
		"id":     escalateTaskID,
	})
	escalateUpdated := e2eutil.ToolObject(t, escalateGetRaw)
	if escalateUpdated["status"] != "todo" {
		t.Errorf("escalate task should remain in 'todo' (not auto-transitioned), got: %v", escalateUpdated["status"])
	}

	// --- Assertion 7: Accept task should also remain in its original status ---

	acceptGetRaw := s.CallTool("tasks", map[string]any{
		"action": "get",
		"id":     acceptTaskID,
	})
	acceptUpdated := e2eutil.ToolObject(t, acceptGetRaw)
	if acceptUpdated["status"] != "todo" {
		t.Errorf("accept task should remain in 'todo', got: %v", acceptUpdated["status"])
	}
}
