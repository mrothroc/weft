package runtime

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"wefthq.dev/weft/test/e2e/internal/e2eutil"
)

// TestE2EKBLearningCycle exercises the full KB learning loop end-to-end:
//
//  1. Create project, release, and task ("Migrate user database")
//  2. Plan review -> mock BFF returns escalate (no KB constraints)
//  3. Verify escalation question appears in review output
//  4. Human records process decision via knowledge tool: "Database migration tasks require design review"
//  5. Decision gets tagged [design-policy] by handleDecide
//  6. Plan review again with new task ("Migrate orders database")
//  7. Mock BFF returns autofix citing the KB decision
//  8. Verify task auto-transitioned to needs_design with citation
//
// This proves the reliability floor rises: a pattern that was escalated is now autofix.
func TestE2EKBLearningCycle(t *testing.T) {
	t.Skip("KB learning cycle requires cloud design-coverage and RSP, now delivered via a review plugin")
	// --- State shared between mock BFF requests ---
	var mu sync.Mutex
	var designCoverageCallCount int32
	var firstTaskID string  // set after task creation, read by mock
	var secondTaskID string // set after second task creation, read by mock
	const decisionID = "kb-decision-dp-001"

	// entityCounter generates unique IDs for BFF data echo responses.
	var entityCounter int64

	// lastDecisionPayload captures the raw_json_payload sent to BFF for
	// the knowledge decide call, so we can verify [design-policy] tagging.
	var lastDecisionPayload string

	// taskStatuses tracks task status updates so GET returns the current state.
	taskStatuses := make(map[string]string)

	// --- Mock BFF server ---
	// Routes:
	//   POST /api/v1/reviews/design-coverage  -- escalate on 1st call, autofix on 2nd
	//   POST /data/v1/decisions               -- KB decide (returns decision with ID)
	//   POST /review/sessions                 -- RSP session create
	//   GET  /review/sessions/*/stream        -- RSP SSE stream (approved result)
	//   /data/v1/*                            -- generic echo for project/release/task CRUD
	mockBFF := e2eutil.NewTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		// --- Design coverage classification ---
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/reviews/design-coverage":
			callNum := atomic.AddInt32(&designCoverageCallCount, 1)

			mu.Lock()
			taskID1 := firstTaskID
			taskID2 := secondTaskID
			mu.Unlock()

			w.Header().Set("Content-Type", "application/json")

			if callNum == 1 {
				// First review: escalate the migration task.
				_ = json.NewEncoder(w).Encode(map[string]any{
					"classifications": []map[string]any{
						{
							"task_id":          taskID1,
							"classification":   "escalate",
							"reasoning":        "Database migration task has no design coverage policy",
							"question":         "Should database migration tasks require a design document?",
							"question_context": "Task involves schema migration with potential data loss risk",
						},
					},
				})
			} else {
				// Second review: autofix, citing the KB decision.
				_ = json.NewEncoder(w).Encode(map[string]any{
					"classifications": []map[string]any{
						{
							"task_id":              taskID2,
							"classification":       "autofix",
							"reasoning":            "Matches existing KB policy requiring design review for database migrations",
							"citation_decision_id": decisionID,
						},
					},
				})
			}

		// --- Knowledge decide ---
		case r.Method == http.MethodPost && r.URL.Path == "/data/v1/decisions":
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)

			mu.Lock()
			if rjp, ok := body["RawJSONPayload"].(string); ok {
				lastDecisionPayload = rjp
			}
			mu.Unlock()

			w.Header().Set("Content-Type", "application/json")
			now := time.Now().UTC().Format(time.RFC3339)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id":                    decisionID,
				"project_id":            body["ProjectID"],
				"decision_type":         body["DecisionType"],
				"title":                 body["Title"],
				"outcome_status":        "decided",
				"confidence_level":      "high",
				"impact_level":          "high",
				"implementation_status": "active",
				"raw_json_payload":      body["RawJSONPayload"],
				"created_at":            now,
				"updated_at":            now,
			})

		// --- RSP session create ---
		case r.Method == http.MethodPost && r.URL.Path == "/review/sessions":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]string{
				"session_id": "kb-e2e-sess",
			})

		// --- RSP SSE stream ---
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/review/sessions/") && strings.HasSuffix(r.URL.Path, "/stream"):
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
				"| Feasibility | 8 | Feasible | - |\n" +
				"| Risk Assessment | 7 | Low | - |\n" +
				"| Resource Allocation | 8 | OK | - |\n" +
				"| Timeline Realism | 7 | Reasonable | - |\n" +
				"| Dependency Management | 8 | Mapped | - |\n" +
				"| Scope Clarity | 8 | Clear | - |\n" +
				"| Strategic Alignment | 8 | Aligned | - |\n"
			completion, _ := json.Marshal(map[string]string{
				"session_id": "kb-e2e-sess",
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

		// --- Generic data echo for CRUD (projects, releases, tasks, etc.) ---
		// Cloud mode routes all data through BFF. We echo the request body
		// with a generated ID and sensible defaults so MCP tools work.
		case strings.HasPrefix(r.URL.Path, "/data/v1/"):
			echoDataRequest(t, w, r, &entityCounter, taskStatuses, &mu)

		default:
			t.Errorf("unexpected mock BFF request: %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer mockBFF.Close()

	// --- Set up test environment ---
	tmpDir := t.TempDir()
	db := filepath.Join(tmpDir, "test.db")
	weftDir := filepath.Join(tmpDir, ".weft")
	if err := os.MkdirAll(weftDir, 0o755); err != nil {
		t.Fatal(err)
	}
	// Cloud mode so knowledge tool is visible (requires Mode 3).
	if err := os.WriteFile(filepath.Join(weftDir, "config.json"), []byte(`{"mode":"cloud"}`), 0o644); err != nil {
		t.Fatal(err)
	}

	token := e2eutil.MakeE2EJWT(t, "kb-cycle@example.com", time.Now().Add(time.Hour))

	s := e2eutil.StartMCPWithEnv(t, db, tmpDir,
		"WEFT_API_URL="+mockBFF.URL,
		"WEFT_API_TOKEN="+token,
	)

	// ========================================================
	// Step 1: Create project, release, and first task
	// ========================================================

	projRaw := s.CallTool("projects", map[string]any{
		"action": "create",
		"name":   "KB Learning Cycle E2E",
	})
	proj := e2eutil.ToolObject(t, projRaw)
	projectID := e2eutil.StringField(t, proj, "id")

	relRaw := s.CallTool("releases", map[string]any{
		"action":     "create",
		"project_id": projectID,
		"name":       "v1.0.0",
	})
	rel := e2eutil.ToolObject(t, relRaw)
	releaseID := e2eutil.StringField(t, rel, "id")

	// Create first task: "Migrate user database" — will trigger escalation.
	task1Raw := s.CallTool("tasks", map[string]any{
		"action":     "create",
		"project_id": projectID,
		"release_id": releaseID,
		"name":       "Migrate user database",
	})
	task1 := e2eutil.ToolObject(t, task1Raw)

	mu.Lock()
	firstTaskID = e2eutil.StringField(t, task1, "id")
	mu.Unlock()

	// ========================================================
	// Step 2: Run plan review — mock BFF returns ESCALATE
	// ========================================================

	review1Raw := s.CallTool("releases", map[string]any{
		"action": "review",
		"id":     releaseID,
	})
	review1 := e2eutil.ToolObject(t, review1Raw)

	// ========================================================
	// Step 3: Verify escalation question in findings
	// ========================================================

	findings1, ok := review1["findings"].([]any)
	if !ok {
		t.Fatalf("review1 findings should be an array, got: %T", review1["findings"])
	}

	foundEscalation := false
	for _, f := range findings1 {
		finding, ok := f.(map[string]any)
		if !ok {
			t.Fatalf("review1 findings item is not an object (got %T) in response: %v", f, review1)
		}
		if finding["severity"] == "HIGH" && finding["category"] == "Design Coverage" {
			msg, _ := finding["message"].(string)
			if strings.Contains(msg, "design") || strings.Contains(msg, "migration") {
				foundEscalation = true
				break
			}
		}
	}
	if !foundEscalation {
		t.Errorf("expected a HIGH Design Coverage escalation finding; got findings: %v", findings1)
	}

	// ========================================================
	// Step 4: Human creates process decision via knowledge tool
	// ========================================================

	decideRaw := s.CallTool("knowledge", map[string]any{
		"action":      "decide",
		"project_id":  projectID,
		"title":       "Database migration tasks require design review",
		"description": "All database migration tasks must have a design document reviewed and approved before implementation can begin. This ensures data integrity and rollback planning.",
		"rationale":   "Escalation from plan review: migration task had no design coverage policy. Risk of data loss without design review.",
	})

	// ========================================================
	// Step 5: Verify decision was tagged [design-policy]
	// ========================================================

	decision := e2eutil.ToolObject(t, decideRaw)
	if decision["id"] != decisionID {
		t.Errorf("decision id = %v, want %s", decision["id"], decisionID)
	}

	// The [design-policy] tag is appended to the description by handleDecide
	// before sending to the BFF. We verify the payload sent to the BFF
	// contains the tag. The mock captures this as lastDecisionPayload.
	mu.Lock()
	capturedPayload := lastDecisionPayload
	mu.Unlock()

	if capturedPayload == "" {
		t.Fatal("BFF should have received a raw_json_payload for the decision")
	}

	var payload map[string]any
	if err := json.Unmarshal([]byte(capturedPayload), &payload); err != nil {
		t.Fatalf("unmarshal decision payload: %v", err)
	}
	desc, _ := payload["description"].(string)
	if !strings.Contains(desc, "[design-policy]") {
		t.Errorf("decision description should contain [design-policy] tag, got: %q", desc)
	}

	// ========================================================
	// Step 6: Create second task and run plan review again
	// ========================================================

	task2Raw := s.CallTool("tasks", map[string]any{
		"action":     "create",
		"project_id": projectID,
		"release_id": releaseID,
		"name":       "Migrate orders database",
	})
	task2 := e2eutil.ToolObject(t, task2Raw)

	mu.Lock()
	secondTaskID = e2eutil.StringField(t, task2, "id")
	mu.Unlock()

	// Verify the second task starts in "todo" status.
	if task2["status"] != "todo" {
		t.Fatalf("task2 initial status = %v, want todo", task2["status"])
	}

	// Run plan review again — mock BFF returns AUTOFIX citing the decision.
	review2Raw := s.CallTool("releases", map[string]any{
		"action": "review",
		"id":     releaseID,
	})
	review2 := e2eutil.ToolObject(t, review2Raw)

	// ========================================================
	// Step 7: Verify autofix finding with KB citation
	// ========================================================

	findings2, ok := review2["findings"].([]any)
	if !ok {
		t.Fatalf("review2 findings should be an array, got: %T", review2["findings"])
	}

	foundAutofix := false
	foundCitation := false
	for _, f := range findings2 {
		finding, ok := f.(map[string]any)
		if !ok {
			t.Fatalf("review2 findings item is not an object (got %T) in response: %v", f, review2)
		}
		if finding["severity"] == "MEDIUM" && finding["category"] == "Design Coverage" {
			foundAutofix = true
			rec, _ := finding["recommendation"].(string)
			if strings.Contains(rec, decisionID) {
				foundCitation = true
			}
		}
	}
	if !foundAutofix {
		t.Errorf("expected a MEDIUM Design Coverage autofix finding in second review; got findings: %v", findings2)
	}
	if !foundCitation {
		t.Errorf("expected autofix finding to cite KB decision %s; got findings: %v", decisionID, findings2)
	}

	// ========================================================
	// Step 8: Verify task auto-transitioned to needs_design
	// ========================================================

	mu.Lock()
	tid2 := secondTaskID
	mu.Unlock()

	task2GetRaw := s.CallTool("tasks", map[string]any{
		"action": "get",
		"id":     tid2,
	})
	task2After := e2eutil.ToolObject(t, task2GetRaw)

	if task2After["status"] != "needs_design" {
		t.Errorf("task2 status after autofix = %v, want needs_design", task2After["status"])
	}

	// ========================================================
	// Verify the full cycle: 2 design-coverage calls were made
	// ========================================================

	finalCallCount := atomic.LoadInt32(&designCoverageCallCount)
	if finalCallCount != 2 {
		t.Errorf("design coverage endpoint called %d times, want 2", finalCallCount)
	}
}

// echoDataRequest handles generic /data/v1/* CRUD requests by returning
// well-formed responses that the BFF storage layer can parse into model types.
// Entity type is inferred from the URL path segment after /data/v1/.
// taskStatuses tracks task status across requests so GET returns the latest state.
func echoDataRequest(t *testing.T, w http.ResponseWriter, r *http.Request, counter *int64, taskStatuses map[string]string, mu *sync.Mutex) {
	t.Helper()
	w.Header().Set("Content-Type", "application/json")
	now := time.Now().UTC().Format(time.RFC3339)

	// Parse: /data/v1/{entity}/{id?}/{sub?}
	rest := strings.TrimPrefix(r.URL.Path, "/data/v1/")
	parts := strings.SplitN(rest, "/", 3)
	entityType := parts[0]
	entityID := ""
	if len(parts) >= 2 {
		entityID = parts[1]
	}

	switch r.Method {
	case http.MethodPost:
		body, _ := io.ReadAll(r.Body)
		var obj map[string]any
		if len(body) > 0 {
			_ = json.Unmarshal(body, &obj)
		}
		if obj == nil {
			obj = map[string]any{}
		}
		id := fmt.Sprintf("%d", atomic.AddInt64(counter, 1))
		resp := buildCreateResponse(entityType, id, obj, now)
		if entityType == "tasks" {
			mu.Lock()
			status, _ := resp["status"].(string)
			if status == "" {
				status = "todo"
			}
			taskStatuses[id] = status
			mu.Unlock()
		}
		_ = json.NewEncoder(w).Encode(resp)

	case http.MethodGet:
		if entityID == "" {
			// List endpoint.
			_ = json.NewEncoder(w).Encode(map[string]any{
				"items":       []any{},
				"total_count": 0,
			})
		} else {
			// Single entity get.
			resp := buildGetResponse(entityType, entityID, now)
			if entityType == "tasks" {
				mu.Lock()
				if s, ok := taskStatuses[entityID]; ok {
					resp["status"] = s
				}
				mu.Unlock()
			}
			_ = json.NewEncoder(w).Encode(resp)
		}

	case http.MethodPut:
		body, _ := io.ReadAll(r.Body)
		var obj map[string]any
		if len(body) > 0 {
			_ = json.Unmarshal(body, &obj)
		}
		if obj == nil {
			obj = map[string]any{}
		}
		resp := buildUpdateResponse(entityType, entityID, obj, now)
		if entityType == "tasks" {
			mu.Lock()
			if s, ok := obj["status"].(string); ok && s != "" {
				taskStatuses[entityID] = s
				resp["status"] = s
			} else if s, ok := taskStatuses[entityID]; ok {
				resp["status"] = s
			}
			mu.Unlock()
		}
		_ = json.NewEncoder(w).Encode(resp)

	case http.MethodDelete:
		w.WriteHeader(http.StatusNoContent)

	default:
		w.WriteHeader(http.StatusMethodNotAllowed)
	}
}

// buildCreateResponse returns a JSON-serializable map that matches what the
// BFF storage layer expects for a created entity. The response must deserialize
// into the corresponding model type (weftlocalmodel.Project, model.Task, model.Release).
func buildCreateResponse(entityType, id string, req map[string]any, now string) map[string]any {
	switch entityType {
	case "tasks":
		// model.Task: id, name (title), status, project_id, release_id, ...
		// Wire request has: journey_id, title, status, release_id, priority, description
		title, _ := req["title"].(string)
		status, _ := req["status"].(string)
		if status == "" {
			status = "todo"
		}
		priority, _ := req["priority"].(string)
		desc, _ := req["description"].(string)
		ac, _ := req["acceptance_criteria"].(string)
		return map[string]any{
			"id":                  id,
			"name":                title,
			"status":              status,
			"priority":            priority,
			"description":         desc,
			"acceptance_criteria": ac,
			"created_at":          now,
			"updated_at":          now,
		}
	case "projects":
		name, _ := req["name"].(string)
		desc, _ := req["description"].(string)
		return map[string]any{
			"id":          id,
			"name":        name,
			"description": desc,
			"status":      "active",
			"created_at":  now,
			"updated_at":  now,
		}
	case "releases":
		name, _ := req["name"].(string)
		desc, _ := req["description"].(string)
		pid, _ := req["project_id"].(string)
		status, _ := req["status"].(string)
		if status == "" {
			status = "planned"
		}
		return map[string]any{
			"id":          id,
			"project_id":  pid,
			"name":        name,
			"description": desc,
			"status":      status,
			"created_at":  now,
			"updated_at":  now,
		}
	case "review-results":
		return map[string]any{
			"id":         id,
			"created_at": now,
			"updated_at": now,
		}
	case "status-transitions":
		return map[string]any{
			"id":         id,
			"created_at": now,
		}
	default:
		// Generic fallback.
		req["id"] = id
		req["created_at"] = now
		req["updated_at"] = now
		return req
	}
}

// buildGetResponse returns a stub response for a single-entity GET.
func buildGetResponse(entityType, id, now string) map[string]any {
	switch entityType {
	case "tasks":
		return map[string]any{
			"id":         id,
			"name":       "",
			"status":     "todo",
			"created_at": now,
			"updated_at": now,
		}
	case "releases":
		return map[string]any{
			"id":         id,
			"name":       "",
			"status":     "planned",
			"created_at": now,
			"updated_at": now,
		}
	default:
		return map[string]any{
			"id":         id,
			"status":     "active",
			"created_at": now,
			"updated_at": now,
		}
	}
}

// buildUpdateResponse returns a response for an entity update.
func buildUpdateResponse(entityType, id string, req map[string]any, now string) map[string]any {
	resp := buildGetResponse(entityType, id, now)
	// Merge request fields into the response.
	for k, v := range req {
		if v != nil {
			resp[k] = v
		}
	}
	resp["id"] = id
	resp["updated_at"] = now
	return resp
}
