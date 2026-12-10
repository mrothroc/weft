package runtime

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
	"wefthq.dev/weft/test/e2e/internal/e2eutil"

	"wefthq.dev/weft/plugins/weft-local/testfixture"
)

// TestE2E_ReviewPipeline tests the full pipeline:
// create project -> create task -> create design -> auth login -> designs review
// This is the walking skeleton proof point for auth + BFF + review service integration.
func TestE2E_ReviewPipeline(t *testing.T) {
	t.Skip("cloud design review pipeline is now delivered via a review plugin; this test exercises removed cloud/review code paths")
	// Track received requests for assertions.
	var mu sync.Mutex
	var receivedReq map[string]any
	var receivedAuth string

	// Mock BFF review service.
	mockBFF := e2eutil.NewTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()

		receivedAuth = r.Header.Get("Authorization")

		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		receivedReq = body

		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"status": "needs_revision",
			"findings": []map[string]any{
				{
					"severity":       "critical",
					"category":       "security",
					"message":        "Missing input validation",
					"recommendation": "Add validation for all user inputs",
				},
				{
					"severity":       "warning",
					"category":       "testing",
					"message":        "Insufficient test coverage",
					"recommendation": "Add edge case tests",
				},
			},
		})
	}))
	defer mockBFF.Close()

	// Set up the test environment.
	tmpDir := t.TempDir()
	db := filepath.Join(tmpDir, "test.db")
	weftDir := filepath.Join(tmpDir, ".weft")
	if err := os.MkdirAll(weftDir, 0o755); err != nil {
		t.Fatal(err)
	}

	token := e2eutil.MakeE2EJWT(t, "review@example.com", time.Now().Add(time.Hour))

	// Step 1: Create a project.
	projOut := e2eutil.MustRunCLIInDir(t, db, tmpDir, "projects", "create", "--name", "Review E2E Project")
	projectID := e2eutil.ExtractID(t, projOut)
	if projectID == "" {
		t.Fatal("project ID should not be empty")
	}

	// Step 2: Create a task.
	taskOut := e2eutil.MustRunCLIInDir(t, db, tmpDir, "tasks", "create", "--project-id", projectID, "--name", "Task for review")
	taskID := e2eutil.ExtractID(t, taskOut)
	if taskID == "" {
		t.Fatal("task ID should not be empty")
	}

	// Step 3: Create a design.
	_, _, err := e2eutil.RunCLIInDir(t, db, tmpDir, testfixture.DesignFlags([]string{"designs", "create", "--task-id", taskID}, e2eutil.ValidDesignContent)...)
	if err != nil {
		t.Fatalf("create design: %v", err)
	}

	// Step 4: Login with auth token.
	loginOut, _, err := e2eutil.RunCLIInDir(t, db, tmpDir, "auth", "login", "--token", token)
	if err != nil {
		t.Fatalf("auth login: %v", err)
	}
	if !strings.Contains(loginOut, "Logged in") {
		t.Errorf("login output should confirm login, got: %q", loginOut)
	}

	// Step 5: Submit design for review.
	reviewOut, reviewErr, err := e2eutil.RunCLIInDirWithEnv(t, db, tmpDir,
		[]string{"WEFT_API_URL=" + mockBFF.URL},
		"designs", "review", "--task", taskID, "--project-name", "Review E2E Project",
	)
	if err != nil {
		t.Fatalf("designs review failed: err=%v\nstdout=%q\nstderr=%q", err, reviewOut, reviewErr)
	}

	// Verify: Review status displayed.
	if !strings.Contains(reviewOut, "NEEDS REVISION") {
		t.Errorf("review output should show NEEDS REVISION, got:\n%s", reviewOut)
	}

	// Verify: Findings displayed.
	if !strings.Contains(reviewOut, "CRITICAL") {
		t.Errorf("review output should show CRITICAL finding, got:\n%s", reviewOut)
	}
	if !strings.Contains(reviewOut, "Missing input validation") {
		t.Errorf("review output should show finding message, got:\n%s", reviewOut)
	}
	if !strings.Contains(reviewOut, "Add validation for all user inputs") {
		t.Errorf("review output should show recommendation, got:\n%s", reviewOut)
	}
	if !strings.Contains(reviewOut, "WARNING") {
		t.Errorf("review output should show WARNING finding, got:\n%s", reviewOut)
	}
	if !strings.Contains(reviewOut, "1 critical") {
		t.Errorf("review output should show severity counts, got:\n%s", reviewOut)
	}

	// Verify: Auth token was sent in request.
	mu.Lock()
	defer mu.Unlock()
	if receivedAuth == "" {
		t.Error("BFF should have received Authorization header")
	}
	if !strings.HasPrefix(receivedAuth, "Bearer ") {
		t.Errorf("Authorization should be Bearer token, got: %s", receivedAuth)
	}

	// Verify: Design document was included in body.
	if receivedReq == nil {
		t.Fatal("BFF should have received a request body")
	}
	if receivedReq["task_id"] != taskID {
		t.Errorf("request task_id = %v, want %s", receivedReq["task_id"], taskID)
	}
	if receivedReq["design_document"] == nil {
		t.Error("request should contain design_document")
	}
	if receivedReq["project_context"] == nil {
		t.Error("request should contain project_context")
	}
	pc, ok := receivedReq["project_context"].(map[string]any)
	if ok && pc["project_name"] != "Review E2E Project" {
		t.Errorf("project_name = %v, want Review E2E Project", pc["project_name"])
	}
}

// TestE2E_ReviewWithoutAuth previously used `knowledge search` as a surrogate
// for "a cloud-gated operation that always requires auth". That premise is no
// longer true: since the CL1 fix, knowledge is plugin-proxied to the local
// weft-local subprocess and `knowledge search` succeeds locally (no auth). The
// core binary no longer bundles an auth plugin (sibling auth tests are skipped
// for the same reason), so there is no cloud-required CLI surrogate left to
// exercise the unauthenticated-failure path here.
func TestE2E_ReviewWithoutAuth(t *testing.T) {
	t.Skip("knowledge is now local plugin-backed (no longer a cloud-auth surrogate); core binary bundles no auth plugin")
}

// TestE2E_ReviewDesignNotFound tests that designs review returns a clear
// error when the task has no design.
func TestE2E_ReviewDesignNotFound(t *testing.T) {
	t.Skip("auth is now plugin-based; core binary does not include auth plugin required for this test")
}

// TestE2E_ReviewApproved tests a successful review with "approved" status.
func TestE2E_ReviewApproved(t *testing.T) {
	t.Skip("cloud design review is now delivered via a review plugin; this test exercises removed cloud/review code paths")
	mockBFF := e2eutil.NewTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"status":   "approved",
			"findings": []any{},
		})
	}))
	defer mockBFF.Close()

	tmpDir := t.TempDir()
	db := filepath.Join(tmpDir, "test.db")
	weftDir := filepath.Join(tmpDir, ".weft")
	if err := os.MkdirAll(weftDir, 0o755); err != nil {
		t.Fatal(err)
	}

	token := e2eutil.MakeE2EJWT(t, "approved@example.com", time.Now().Add(time.Hour))

	// Set up: project -> task -> design -> login.
	projOut := e2eutil.MustRunCLIInDir(t, db, tmpDir, "projects", "create", "--name", "Approved Project")
	projectID := e2eutil.ExtractID(t, projOut)
	taskOut := e2eutil.MustRunCLIInDir(t, db, tmpDir, "tasks", "create", "--project-id", projectID, "--name", "Approved task")
	taskID := e2eutil.ExtractID(t, taskOut)
	_, _, _ = e2eutil.RunCLIInDir(t, db, tmpDir, testfixture.DesignFlags([]string{"designs", "create", "--task-id", taskID}, e2eutil.ValidDesignContent)...)
	_, _, _ = e2eutil.RunCLIInDir(t, db, tmpDir, "auth", "login", "--token", token)

	// Review.
	stdout, _, err := e2eutil.RunCLIInDirWithEnv(t, db, tmpDir,
		[]string{"WEFT_API_URL=" + mockBFF.URL},
		"designs", "review", "--task", taskID,
	)
	if err != nil {
		t.Fatalf("designs review failed: %v", err)
	}
	if !strings.Contains(stdout, "APPROVED") {
		t.Errorf("review output should show APPROVED, got:\n%s", stdout)
	}
	if !strings.Contains(stdout, "No findings") {
		t.Errorf("review output should show no findings, got:\n%s", stdout)
	}
}

// TestE2E_ReviewNoBFFURL previously used `knowledge decide` as a surrogate for
// "a cloud-required command that fails without WEFT_API_URL". That premise is no
// longer true: since the CL1 fix, knowledge is plugin-proxied to the local
// weft-local subprocess, so `knowledge decide` reaches the plugin regardless of
// WEFT_API_URL and fails with a decisions-tool redirect (INVALID_PARAMS), not a
// missing-BFF-URL error. There is no cloud-required CLI surrogate left in the
// core binary to exercise this path.
func TestE2E_ReviewNoBFFURL(t *testing.T) {
	t.Skip("knowledge is now local plugin-backed (no longer a missing-BFF-URL surrogate); no cloud-required CLI command remains in the core binary")
}
