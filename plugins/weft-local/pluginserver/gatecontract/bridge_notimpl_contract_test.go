package gatecontract_test

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"wefthq.dev/weft/plugins/weft-local/pluginserver"
	"wefthq.dev/weft/plugins/weft-local/pluginserver/internal/servertest"
)

func testNotImplServer(t *testing.T) *pluginserver.Server {
	t.Helper()
	return testGatesServer(t)
}

func TestContract_TasksListEscalations_EmptyWhenNoStore(t *testing.T) {
	server := testNotImplServer(t)
	resp := servertest.StdioRoundtrip(t, server, "tasks", "list_escalations", json.RawMessage(`{}`))
	servertest.AssertNoProtocolError(t, resp)

	var result map[string]any
	if err := json.Unmarshal(resp.Result, &result); err != nil {
		t.Fatalf("result is not valid JSON: %v", err)
	}
	if _, ok := result["data"]; !ok {
		t.Fatalf("result missing data field: %v", result)
	}
}

func TestContract_TasksResolveEscalation_NoStore(t *testing.T) {
	server := testNotImplServer(t)
	resp := servertest.StdioRoundtrip(t, server, "tasks", "resolve_escalation", json.RawMessage(`{"id":"test-id","answer":"yes"}`))
	if resp.Error == nil {
		t.Fatal("expected error when escalation store is not wired")
	}
	if resp.Error.Code == "NOT_IMPLEMENTED" {
		t.Fatalf("got NOT_IMPLEMENTED protocol error, want a real error: %v", resp.Error)
	}
}

func TestContract_ReleasesReview_RealVerdict(t *testing.T) {
	server := testNotImplServer(t)

	projectResp := servertest.StdioRoundtrip(t, server, "projects", "create", json.RawMessage(`{"name":"review-contract-project"}`))
	servertest.AssertNoProtocolError(t, projectResp)
	var projectResult struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(projectResp.Result, &projectResult); err != nil {
		t.Fatalf("unmarshal project: %v", err)
	}
	if projectResult.ID == "" {
		t.Fatal("project ID is empty")
	}

	releaseParams := fmt.Sprintf(`{"project_id":%q,"name":"test-release","description":"test"}`, projectResult.ID)
	createResp := servertest.StdioRoundtrip(t, server, "releases", "create", json.RawMessage(releaseParams))
	servertest.AssertNoProtocolError(t, createResp)
	var releaseResult struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(createResp.Result, &releaseResult); err != nil {
		t.Fatalf("unmarshal release: %v", err)
	}
	if releaseResult.ID == "" {
		t.Fatal("release ID is empty")
	}

	reviewParams := fmt.Sprintf(`{"id":%q}`, releaseResult.ID)
	reviewResp := servertest.StdioRoundtrip(t, server, "releases", "review", json.RawMessage(reviewParams))
	servertest.AssertNoProtocolError(t, reviewResp)

	var reviewResult map[string]any
	if err := json.Unmarshal(reviewResp.Result, &reviewResult); err != nil {
		t.Fatalf("unmarshal review result: %v", err)
	}
	if _, ok := reviewResult["passed"]; !ok {
		t.Fatalf("review result missing passed field: %v", reviewResult)
	}
	disposition, _ := reviewResult["disposition"].(string)
	if disposition == "" {
		t.Fatalf("disposition is empty: %v", reviewResult)
	}
}

func TestContract_CodeReview_RealVerdict(t *testing.T) {
	// code.review confines reads to the project root, so the reviewed file must
	// live inside the server's root.
	tmpDir := t.TempDir()
	server := servertest.NewServer(t, tmpDir)

	goFile := filepath.Join(tmpDir, "sample.go")
	if err := os.WriteFile(goFile, []byte("package sample\n\nfunc Hello() string { return \"hello\" }\n"), 0644); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	params := fmt.Sprintf(`{"code_files":%q,"guidance":"review sample function"}`, goFile)
	resp := servertest.StdioRoundtrip(t, server, "code", "review", json.RawMessage(params))
	servertest.AssertNoProtocolError(t, resp)

	var result map[string]any
	if err := json.Unmarshal(resp.Result, &result); err != nil {
		t.Fatalf("unmarshal code review result: %v", err)
	}
	disposition, _ := result["disposition"].(string)
	if disposition == "" {
		t.Fatalf("disposition is empty: %v", result)
	}
	if _, ok := result["source"]; !ok {
		t.Fatalf("code review result missing source field: %v", result)
	}
}

// TestContract_CodeReview_RejectsRelativePaths verifies the security guard:
// relative paths in code_files must be rejected with an INVALID_PARAMS error.
func TestContract_CodeReview_RejectsRelativePaths(t *testing.T) {
	server := testNotImplServer(t)
	params := `{"code_files":"relative/path/sample.go","guidance":"review"}`
	resp := servertest.StdioRoundtrip(t, server, "code", "review", json.RawMessage(params))
	// Must return a protocol error (INVALID_PARAMS) — relative paths are rejected
	if resp.Error == nil {
		t.Fatalf("expected INVALID_PARAMS error for relative path, got result: %s", resp.Result)
	}
	if resp.Error.Code != "INVALID_PARAMS" {
		t.Fatalf("error code = %q, want INVALID_PARAMS", resp.Error.Code)
	}
}

// TestContract_CodeReview_RejectsPathOutsideRoot guards the security requirement
// that code.review must not read an absolute path that lies outside the
// configured project root (an absolute-path check alone would admit /etc/passwd).
func TestContract_CodeReview_RejectsPathOutsideRoot(t *testing.T) {
	root := t.TempDir()
	server := servertest.NewServer(t, root)

	// A real, readable file OUTSIDE the project root.
	outside := t.TempDir()
	outsideFile := filepath.Join(outside, "secret.go")
	if err := os.WriteFile(outsideFile, []byte("package secret\n"), 0644); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	params := fmt.Sprintf(`{"code_files":%q,"guidance":"review"}`, outsideFile)
	resp := servertest.StdioRoundtrip(t, server, "code", "review", json.RawMessage(params))
	if resp.Error == nil {
		t.Fatalf("expected INVALID_PARAMS for a path outside the project root, got result: %s", resp.Result)
	}
	if resp.Error.Code != "INVALID_PARAMS" {
		t.Fatalf("error code = %q, want INVALID_PARAMS", resp.Error.Code)
	}
}

// TestContract_CodeStatus_TerminalEnvelope pins the code.status contract over
// stdio: because weft-local reviews are synchronous (an --async review returns
// its result inline), a status poll returns a well-formed terminal envelope for
// the requested session — echoing the session_id with done=true — rather than a
// bare "not_applicable" marker. This is the local-provider shape of the shared
// async status surface (matching localReviewStatus); a cloud review plugin
// supersedes it with true streaming progress.
func TestContract_CodeStatus_TerminalEnvelope(t *testing.T) {
	server := testNotImplServer(t)
	resp := servertest.StdioRoundtrip(t, server, "code", "status", json.RawMessage(`{"session_id":"test-session"}`))
	servertest.AssertNoProtocolError(t, resp)

	var result map[string]any
	if err := json.Unmarshal(resp.Result, &result); err != nil {
		t.Fatalf("unmarshal code status result: %v", err)
	}
	if result["session_id"] != "test-session" {
		t.Fatalf("code status session_id = %v, want test-session: %v", result["session_id"], result)
	}
	if result["done"] != true {
		t.Fatalf("code status done = %v, want true: %v", result["done"], result)
	}
	if result["state"] != "completed" {
		t.Fatalf("code status state = %v, want completed: %v", result["state"], result)
	}
}
