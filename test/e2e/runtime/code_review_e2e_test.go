package runtime

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
	"wefthq.dev/weft/test/e2e/internal/e2eutil"
)

// rspMockBFF creates an httptest.Server that implements the RSP session protocol
// for code reviews. onProjectData is called with the decoded project_data when a
// session is created. resultJSON is returned in the SSE completion event.
func rspMockBFF(t *testing.T, resultJSON string, onProjectData func(projectData map[string]any)) *httptest.Server {
	t.Helper()
	return e2eutil.NewTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/review/sessions":
			var body struct {
				ReviewType  string          `json:"review_type"`
				ContextMode string          `json:"context_mode"`
				ProjectData json.RawMessage `json:"project_data,omitempty"`
			}
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Errorf("decode session request: %v", err)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			if onProjectData != nil && body.ProjectData != nil {
				var pd map[string]any
				if err := json.Unmarshal(body.ProjectData, &pd); err != nil {
					t.Errorf("unmarshal project_data: %v", err)
				} else {
					onProjectData(pd)
				}
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]string{
				"session_id": "e2e-sess",
			})

		case r.Method == http.MethodGet && r.URL.Path == "/review/sessions/e2e-sess/stream":
			w.Header().Set("Content-Type", "text/event-stream")
			w.Header().Set("Cache-Control", "no-cache")
			flusher, ok := w.(http.Flusher)
			if !ok {
				t.Error("response writer does not support flushing")
				return
			}
			completion := map[string]string{
				"session_id": "e2e-sess",
				"status":     "completed",
				"result":     resultJSON,
			}
			completionJSON, _ := json.Marshal(completion)
			if _, err := fmt.Fprintf(w, "event: connected\ndata: {}\n\n"); err != nil {
				t.Errorf("write SSE event: %v", err)
				return
			}
			flusher.Flush()
			if _, err := fmt.Fprintf(w, "event: completed\ndata: %s\n\n", completionJSON); err != nil {
				t.Errorf("write SSE event: %v", err)
				return
			}
			flusher.Flush()

		default:
			t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
}

// setupCodeReviewEnv creates a temp directory with a .weft/config.json set to
// "cloud" mode so the code tool is visible at startup. Returns the tmpDir and
// no explicit DB override: the remote fixture does not consume a local store.
// The code tool requires ModeAuthenticated (Mode 2+) to be visible. Mode is
// determined from config.json at startup: "cloud" or "local" combined with
// a valid session token yields ModeCloud or ModeAuthenticated respectively.
func setupCodeReviewEnv(t *testing.T) (tmpDir, db string) {
	t.Helper()
	tmpDir = t.TempDir()
	weftDir := filepath.Join(tmpDir, ".weft")
	if err := os.MkdirAll(weftDir, 0o755); err != nil {
		t.Fatal(err)
	}
	// Write config.json with mode="cloud" so the binary starts in cloud mode
	// when a valid token is present. This makes the code tool visible.
	if err := os.WriteFile(filepath.Join(weftDir, "config.json"), []byte(`{"mode":"cloud"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	e2eutil.InstallMockExampleCloudPlugin(t, tmpDir)
	return tmpDir, db
}

// TestCodeReviewE2E_FullPipeline tests the full code review pipeline via MCP:
// auth login -> submit code files (read from disk) -> receive findings -> final verdict.
// This is the synchronous (non-streaming) path using the RSP protocol.
func TestCodeReviewE2E_FullPipeline(t *testing.T) {
	t.Skip("cloud code review is now delivered via a review plugin")
	var mu sync.Mutex
	var receivedAuth string
	var receivedProjectData map[string]any

	// Build the structured JSON response the mock review service returns.
	reviewResult, _ := json.Marshal(map[string]any{
		"status": "needs_revision",
		"findings": []map[string]any{
			{
				"severity":       "critical",
				"category":       "security",
				"message":        "SQL injection vulnerability in query builder",
				"recommendation": "Use parameterized queries instead of string concatenation",
			},
			{
				"severity":       "warning",
				"category":       "performance",
				"message":        "Unbounded loop in data processor",
				"recommendation": "Add iteration limit or use streaming",
			},
			{
				"severity":       "info",
				"category":       "maintainability",
				"message":        "Consider extracting helper function",
				"recommendation": "Move repeated logic to shared utility",
			},
		},
	})

	innerBFF := rspMockBFF(t, string(reviewResult), func(pd map[string]any) {
		mu.Lock()
		defer mu.Unlock()
		receivedProjectData = pd
	})
	defer innerBFF.Close()

	// Wrap the inner BFF to capture the Authorization header.
	mockBFF := e2eutil.NewTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		receivedAuth = r.Header.Get("Authorization")
		mu.Unlock()
		innerBFF.Config.Handler.ServeHTTP(w, r)
	}))
	defer mockBFF.Close()

	tmpDir, db := setupCodeReviewEnv(t)
	token := e2eutil.MakeE2EJWT(t, "codereview@example.com", time.Now().Add(time.Hour))

	// Write code files to disk — the tool reads from disk now.
	queryFile := filepath.Join(tmpDir, "query.go")
	if err := os.WriteFile(queryFile, []byte("package db\n\nfunc Query(table, where string) string {\n\treturn \"SELECT * FROM \" + table + \" WHERE \" + where\n}"), 0o644); err != nil {
		t.Fatal(err)
	}
	loopFile := filepath.Join(tmpDir, "loop.go")
	if err := os.WriteFile(loopFile, []byte("package processor\n\nfunc Process(items []string) {\n\tfor {\n\t\t// process\n\t}\n}"), 0o644); err != nil {
		t.Fatal(err)
	}

	// Start MCP with BFF URL pointing at mock, and pre-auth token.
	s := e2eutil.StartMCPWithEnv(t, db, tmpDir,
		"WEFT_API_URL="+mockBFF.URL,
		"WEFT_API_TOKEN="+token,
	)

	// Step 1: Verify auth status shows logged in.
	statusRaw := s.CallTool("auth", map[string]any{"action": "status"})
	status := e2eutil.ToolObject(t, statusRaw)
	if status["logged_in"] != true {
		t.Fatalf("expected logged_in=true, got: %v", status["logged_in"])
	}

	// Step 2: Submit code for review using code_files (comma-separated paths) and guidance.
	codeFiles := queryFile + "," + loopFile
	reviewRaw := s.CallTool("code", map[string]any{
		"action":     "review",
		"code_files": codeFiles,
		"guidance":   "Implemented query builder and data processor",
		"focus":      "all",
	})
	resp := e2eutil.ToolObject(t, reviewRaw)

	// Verify status.
	if resp["status"] != "needs_revision" {
		t.Errorf("review status = %v, want needs_revision", resp["status"])
	}

	// Verify findings. The pipeline aggregates StaticGate findings (e.g., missing
	// test files) with cloud gate findings, so the count may exceed the 3 cloud findings.
	findings, ok := resp["findings"].([]any)
	if !ok {
		t.Fatalf("findings should be an array, got: %T", resp["findings"])
	}
	if len(findings) < 3 {
		t.Errorf("findings count = %d, want at least 3", len(findings))
	}

	// Search through all findings for the SQL injection critical finding from the cloud gate.
	foundSQLInjection := false
	for _, f := range findings {
		fm, ok := f.(map[string]any)
		if !ok {
			t.Fatalf("findings item is not an object (got %T) in response: %v", f, resp)
		}
		if msg, ok := fm["message"].(string); ok && strings.Contains(msg, "SQL injection") {
			foundSQLInjection = true
			if fm["severity"] != "critical" {
				t.Errorf("SQL injection finding severity = %v, want critical", fm["severity"])
			}
			if fm["category"] != "security" {
				t.Errorf("SQL injection finding category = %v, want security", fm["category"])
			}
			break
		}
	}
	if !foundSQLInjection {
		t.Error("expected SQL injection finding not found in response")
	}

	// Verify summary field is present. The summary counts lowercase severity levels
	// ("critical", "warning", "info") so StaticGate's uppercase "MEDIUM" findings
	// do not affect the count for the cloud gate's 1 critical finding.
	if resp["summary"] == nil {
		t.Error("response should contain summary")
	}
	summary := e2eutil.StringField(t, resp, "summary")
	if !strings.Contains(summary, "1 critical") {
		t.Errorf("summary should mention 1 critical, got: %s", summary)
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

	// Verify: Wire format — file_path and file_content were sent in project_data.
	if receivedProjectData == nil {
		t.Fatal("BFF should have received project_data in session request")
	}
	if receivedProjectData["file_path"] == nil {
		t.Error("project_data should contain file_path")
	}
	if receivedProjectData["file_content"] == nil {
		t.Error("project_data should contain file_content")
	}

	// Verify: Guidance was sent as context in project_data.
	if receivedProjectData["context"] != "Implemented query builder and data processor" {
		t.Errorf("project_data.context = %v, want %q", receivedProjectData["context"], "Implemented query builder and data processor")
	}

	// Verify: Multiple files are sent in the "files" map.
	filesMap, ok := receivedProjectData["files"].(map[string]any)
	if !ok || len(filesMap) != 2 {
		t.Errorf("project_data.files should be a map with 2 entries, got: %v", receivedProjectData["files"])
	}
}

// TestCodeReviewE2E_Streaming tests that findings are received in order
// via the synchronous code review path.
func TestCodeReviewE2E_Streaming(t *testing.T) {
	t.Skip("cloud code review is now delivered via a review plugin")
	// For the synchronous path, we verify that findings arrive in order.
	var findingsOrder []string

	reviewResult, _ := json.Marshal(map[string]any{
		"status": "needs_revision",
		"findings": []map[string]any{
			{"severity": "critical", "category": "security", "message": "First finding", "recommendation": "Fix first"},
			{"severity": "warning", "category": "testing", "message": "Second finding", "recommendation": "Fix second"},
			{"severity": "info", "category": "style", "message": "Third finding", "recommendation": "Fix third"},
		},
	})

	mockBFF := rspMockBFF(t, string(reviewResult), nil)
	defer mockBFF.Close()

	tmpDir, db := setupCodeReviewEnv(t)
	token := e2eutil.MakeE2EJWT(t, "streaming@example.com", time.Now().Add(time.Hour))

	// Write a temp file for code_files.
	mainFile := filepath.Join(tmpDir, "main.go")
	if err := os.WriteFile(mainFile, []byte("package main"), 0o644); err != nil {
		t.Fatal(err)
	}

	s := e2eutil.StartMCPWithEnv(t, db, tmpDir,
		"WEFT_API_URL="+mockBFF.URL,
		"WEFT_API_TOKEN="+token,
	)

	reviewRaw := s.CallTool("code", map[string]any{
		"action":     "review",
		"code_files": mainFile,
		"guidance":   "Basic main package implementation",
	})
	resp := e2eutil.ToolObject(t, reviewRaw)

	findings, ok := resp["findings"].([]any)
	if !ok {
		t.Fatalf("findings should be an array")
	}
	// The pipeline may add StaticGate findings alongside cloud gate findings.
	if len(findings) < 3 {
		t.Fatalf("expected at least 3 findings, got %d", len(findings))
	}

	// Collect messages from all findings.
	for _, f := range findings {
		fm, ok := f.(map[string]any)
		if !ok {
			t.Fatalf("findings item is not an object (got %T) in response: %v", f, resp)
		}
		if msg, ok := fm["message"].(string); ok {
			findingsOrder = append(findingsOrder, msg)
		}
	}

	// Verify the three cloud gate findings appear in the response (in order
	// relative to each other, though StaticGate findings may be interspersed).
	expectedMessages := []string{"First finding", "Second finding", "Third finding"}
	for _, want := range expectedMessages {
		found := false
		for _, msg := range findingsOrder {
			if msg == want {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("expected finding %q not found in findings: %v", want, findingsOrder)
		}
	}
}

// TestCodeReviewE2E_Unauthenticated verifies that the bundled static provider
// reviews code successfully without authentication.
func TestCodeReviewE2E_Unauthenticated(t *testing.T) {
	mockBFF := e2eutil.NewTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Fatal("BFF should not be called without auth")
	}))
	defer mockBFF.Close()

	tmpDir := t.TempDir()
	db := filepath.Join(tmpDir, "test.db")
	weftDir := filepath.Join(tmpDir, ".weft")
	_ = os.MkdirAll(weftDir, 0o755)
	// Do NOT write a config with mode="cloud" — leave mode as default (basic/local)
	// so the binary starts in Mode 1 (no config + no token = ModeLocal).

	// Write a temp file so the test has a valid path for the bundled static review.
	mainFile := filepath.Join(tmpDir, "main.go")
	_ = os.WriteFile(mainFile, []byte("package main"), 0o644)

	// No auth token — Mode 1.
	s := e2eutil.StartMCPWithEnv(t, db, tmpDir,
		"WEFT_API_URL="+mockBFF.URL,
		"WEFT_API_TOKEN=",
		"WEFT_AUTH_TOKEN=",
	)

	resp := s.TryCallTool("code", map[string]any{
		"action":     "review",
		"code_files": mainFile,
		"guidance":   "Test unauthenticated",
	})
	if resp.Error != nil {
		t.Fatalf("bundled code review returned protocol error: %s", resp.Error)
	}
	result := e2eutil.ParseToolResult(t, resp.Result)
	if result.IsError || len(result.Content) == 0 || !strings.Contains(result.Content[0].Text, `"provider":"weft-local"`) {
		t.Fatalf("local review not available without auth: %s", resp.Result)
	}
	catalog := s.Send("tools/list", map[string]any{})
	if catalog.Error != nil || !strings.Contains(string(catalog.Result), `"name":"code"`) {
		t.Fatalf("bundled MCP catalog omitted code: %+v", catalog)
	}
}

// TestCodeReviewE2E_MissingFiles verifies that code review fails when no
// code_files are provided.
func TestCodeReviewE2E_MissingFiles(t *testing.T) {
	mockBFF := e2eutil.NewTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Fatal("BFF should not be called for missing files")
	}))
	defer mockBFF.Close()

	tmpDir, db := setupCodeReviewEnv(t)
	e2eutil.InstallMockExampleCloudPlugin(t, tmpDir)
	token := e2eutil.MakeE2EJWT(t, "nofiles@example.com", time.Now().Add(time.Hour))

	s := e2eutil.StartMCPWithEnv(t, db, tmpDir,
		"WEFT_API_URL="+mockBFF.URL,
		"WEFT_API_TOKEN="+token,
	)

	// Omit code_files; the handler checks guidance first, but code_files is
	// also required. Either way, the error should mention "invalid".
	raw := s.CallTool("code", map[string]any{
		"action":   "review",
		"guidance": "Test missing files",
	})
	result := e2eutil.ParseToolResult(t, raw)
	if !result.IsError {
		t.Fatal("code review without code_files should return isError")
	}
	text := result.Content[0].Text
	if !strings.Contains(text, "invalid") {
		t.Errorf("error should mention 'invalid', got: %q", text)
	}
}

// TestCodeReviewE2E_Approved tests a successful review with "approved" status
// and zero findings.
func TestCodeReviewE2E_Approved(t *testing.T) {
	t.Skip("cloud code review is now delivered via a review plugin")
	reviewResult, _ := json.Marshal(map[string]any{
		"status":   "approved",
		"findings": []any{},
	})

	mockBFF := rspMockBFF(t, string(reviewResult), nil)
	defer mockBFF.Close()

	tmpDir, db := setupCodeReviewEnv(t)
	token := e2eutil.MakeE2EJWT(t, "approved@example.com", time.Now().Add(time.Hour))

	// Write a clean Go file to disk.
	cleanFile := filepath.Join(tmpDir, "clean.go")
	if err := os.WriteFile(cleanFile, []byte("package clean\n\nfunc Hello() string { return \"hello\" }"), 0o644); err != nil {
		t.Fatal(err)
	}

	s := e2eutil.StartMCPWithEnv(t, db, tmpDir,
		"WEFT_API_URL="+mockBFF.URL,
		"WEFT_API_TOKEN="+token,
	)

	raw := s.CallTool("code", map[string]any{
		"action":     "review",
		"code_files": cleanFile,
		"guidance":   "Simple greeting function, no side effects",
		"focus":      "all",
	})
	resp := e2eutil.ToolObject(t, raw)

	if resp["status"] != "approved" {
		t.Errorf("status = %v, want approved", resp["status"])
	}
	// The pipeline may add StaticGate findings (e.g., missing test files) even
	// when the cloud review approves. The cloud verdict is preserved in "status".
	// Only verify that no critical/security findings from the cloud gate are present.
	if findings, ok := resp["findings"].([]any); ok {
		for _, f := range findings {
			fm, ok := f.(map[string]any)
			if !ok {
				t.Fatalf("findings item is not an object (got %T) in response: %v", f, resp)
			}
			if fm["severity"] == "critical" && fm["category"] == "security" {
				t.Errorf("approved review should not have critical security findings, got: %v", fm)
			}
		}
	}
}

// TestCodeReviewE2E_GuidancePassedToBFF verifies that the guidance parameter is
// correctly forwarded to the BFF as "context" in the project_data wire format.
func TestCodeReviewE2E_GuidancePassedToBFF(t *testing.T) {
	t.Skip("cloud code review is now delivered via a review plugin")
	var mu sync.Mutex
	var receivedContext string

	reviewResult, _ := json.Marshal(map[string]any{
		"status":   "approved",
		"findings": []any{},
	})

	mockBFF := rspMockBFF(t, string(reviewResult), func(pd map[string]any) {
		mu.Lock()
		defer mu.Unlock()
		if ctx, ok := pd["context"].(string); ok {
			receivedContext = ctx
		}
	})
	defer mockBFF.Close()

	tmpDir, db := setupCodeReviewEnv(t)
	token := e2eutil.MakeE2EJWT(t, "guidance@example.com", time.Now().Add(time.Hour))

	mainFile := filepath.Join(tmpDir, "main.go")
	if err := os.WriteFile(mainFile, []byte("package main"), 0o644); err != nil {
		t.Fatal(err)
	}

	s := e2eutil.StartMCPWithEnv(t, db, tmpDir,
		"WEFT_API_URL="+mockBFF.URL,
		"WEFT_API_TOKEN="+token,
	)

	s.CallTool("code", map[string]any{
		"action":     "review",
		"code_files": mainFile,
		"guidance":   "Optimized the hot path for performance",
		"focus":      "performance",
	})

	mu.Lock()
	defer mu.Unlock()
	if receivedContext != "Optimized the hot path for performance" {
		t.Errorf("BFF received context = %q, want %q", receivedContext, "Optimized the hot path for performance")
	}
}
