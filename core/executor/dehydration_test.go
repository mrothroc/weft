package executor

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func TestDehydrationPayloadJSONRoundTrip(t *testing.T) {
	payload := DehydrationPayload{
		WorkspacePatch: []byte("diff --git a/main.go b/main.go\n--- a/main.go\n+++ b/main.go\n@@ -1 +1 @@\n-old\n+new\n"),
		PatchFormat:    PatchFormatGitDiffUnified,
		ProcessState:   "waiting_for_human",
		Model:          "claude-sonnet-4-20250514",
		RevisionCount:  3,
		GateHistory: []GateAttempt{
			{
				AttemptNumber: 1,
				GateName:      "code_review",
				Disposition:   "FAILED",
				Findings:      []string{"missing tests"},
			},
			{
				AttemptNumber: 2,
				GateName:      "code_review",
				Disposition:   "PASSED",
				Findings:      nil,
			},
		},
		ImageDigest:    "sha256:abc123def456",
		EngineMetadata: map[string]string{"region": "us-east1"},
	}

	data, err := json.Marshal(payload)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}

	var decoded DehydrationPayload
	if err := json.Unmarshal(data, &decoded); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}

	if string(decoded.WorkspacePatch) != string(payload.WorkspacePatch) {
		t.Errorf("workspace patch mismatch: got %q, want %q", decoded.WorkspacePatch, payload.WorkspacePatch)
	}
	if decoded.PatchFormat != PatchFormatGitDiffUnified {
		t.Errorf("patch format: got %q, want %q", decoded.PatchFormat, PatchFormatGitDiffUnified)
	}
	if decoded.ProcessState != "waiting_for_human" {
		t.Errorf("process state: got %q, want %q", decoded.ProcessState, "waiting_for_human")
	}
	if decoded.Model != "claude-sonnet-4-20250514" {
		t.Errorf("model: got %q, want %q", decoded.Model, "claude-sonnet-4-20250514")
	}
	if decoded.RevisionCount != 3 {
		t.Errorf("revision count: got %d, want 3", decoded.RevisionCount)
	}
	if len(decoded.GateHistory) != 2 {
		t.Fatalf("gate history length: got %d, want 2", len(decoded.GateHistory))
	}
	if decoded.GateHistory[0].GateName != "code_review" {
		t.Errorf("gate history[0] name: got %q, want %q", decoded.GateHistory[0].GateName, "code_review")
	}
	if decoded.ImageDigest != "sha256:abc123def456" {
		t.Errorf("image digest: got %q, want %q", decoded.ImageDigest, "sha256:abc123def456")
	}
	if decoded.EngineMetadata["region"] != "us-east1" {
		t.Errorf("engine metadata region: got %q, want %q", decoded.EngineMetadata["region"], "us-east1")
	}
}

func TestDehydrationPayloadJSONEmptyFields(t *testing.T) {
	payload := DehydrationPayload{
		WorkspacePatch: nil,
		PatchFormat:    PatchFormatGitDiffUnified,
		ProcessState:   "waiting_for_human",
	}

	data, err := json.Marshal(payload)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}

	var decoded DehydrationPayload
	if err := json.Unmarshal(data, &decoded); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}

	if decoded.WorkspacePatch != nil {
		t.Errorf("expected nil workspace patch, got %v", decoded.WorkspacePatch)
	}
	if decoded.Model != "" {
		t.Errorf("expected empty model, got %q", decoded.Model)
	}
	if decoded.GateHistory != nil {
		t.Errorf("expected nil gate history, got %v", decoded.GateHistory)
	}
	if decoded.ImageDigest != "" {
		t.Errorf("expected empty image digest, got %q", decoded.ImageDigest)
	}
	if decoded.EngineMetadata != nil {
		t.Errorf("expected nil engine metadata, got %v", decoded.EngineMetadata)
	}
}

func TestEscalationEventWithDehydration(t *testing.T) {
	evt := EscalationEvent{
		TaskID:   "task-123",
		Reason:   "WAITING_FOR_HUMAN",
		Question: "What should we do?",
		Options:  []string{"A", "B", "C"},
		Dehydration: &DehydrationPayload{
			WorkspacePatch: []byte("patch data"),
			PatchFormat:    PatchFormatGitDiffUnified,
			ProcessState:   "waiting_for_human",
			ImageDigest:    "sha256:abc",
		},
	}

	data, err := json.Marshal(evt)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}

	var decoded EscalationEvent
	if err := json.Unmarshal(data, &decoded); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}

	if decoded.Dehydration == nil {
		t.Fatal("expected non-nil dehydration")
	}
	if string(decoded.Dehydration.WorkspacePatch) != "patch data" {
		t.Errorf("workspace patch: got %q, want %q", decoded.Dehydration.WorkspacePatch, "patch data")
	}
}

func TestEscalationEventWithoutDehydration(t *testing.T) {
	evt := EscalationEvent{
		TaskID:   "task-123",
		Reason:   "BUDGET_EXHAUSTED",
		Question: "Budget exceeded",
	}

	data, err := json.Marshal(evt)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}

	// Verify "dehydration" key is omitted from JSON.
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		t.Fatalf("unmarshal raw: %v", err)
	}
	if _, ok := raw["dehydration"]; ok {
		t.Error("expected dehydration field to be omitted from JSON when nil")
	}

	var decoded EscalationEvent
	if err := json.Unmarshal(data, &decoded); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if decoded.Dehydration != nil {
		t.Errorf("expected nil dehydration, got %+v", decoded.Dehydration)
	}
}

// setupGitRepo creates a temporary git repo with an initial commit.
// Returns the repo path.
func setupGitRepo(t *testing.T) string {
	t.Helper()

	dir := t.TempDir()

	// Check git is available.
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}

	cmds := [][]string{
		{"git", "init"},
		{"git", "config", "user.email", "test@test.com"},
		{"git", "config", "user.name", "Test"},
	}
	for _, args := range cmds {
		cmd := exec.Command(args[0], args[1:]...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("setup %v: %v\n%s", args, err, out)
		}
	}

	// Create a file and make initial commit.
	if err := os.WriteFile(filepath.Join(dir, "main.go"), []byte("package main\n"), 0644); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{
		{"git", "add", "."},
		{"git", "commit", "-m", "initial"},
	} {
		cmd := exec.Command(args[0], args[1:]...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("setup %v: %v\n%s", args, err, out)
		}
	}

	return dir
}

func TestGitDehydratorWithModifications(t *testing.T) {
	dir := setupGitRepo(t)

	// Modify the file.
	if err := os.WriteFile(filepath.Join(dir, "main.go"), []byte("package main\n\nfunc main() {}\n"), 0644); err != nil {
		t.Fatal(err)
	}

	dehydrator := NewGitDehydrator()
	workspace := &Workspace{RootDir: dir, TaskID: "test-task"}
	ctx := context.Background()

	payload, err := dehydrator.Dehydrate(ctx, workspace, DehydrationContext{
		ProcessState:  "waiting_for_human",
		Model:         "test-model",
		RevisionCount: 2,
		ImageDigest:   "sha256:testdigest",
	})
	if err != nil {
		t.Fatalf("dehydrate: %v", err)
	}

	if len(payload.WorkspacePatch) == 0 {
		t.Error("expected non-empty workspace patch")
	}
	if payload.PatchFormat != PatchFormatGitDiffUnified {
		t.Errorf("patch format: got %q, want %q", payload.PatchFormat, PatchFormatGitDiffUnified)
	}
	if payload.ProcessState != "waiting_for_human" {
		t.Errorf("process state: got %q, want %q", payload.ProcessState, "waiting_for_human")
	}
	if payload.Model != "test-model" {
		t.Errorf("model: got %q, want %q", payload.Model, "test-model")
	}
	if payload.RevisionCount != 2 {
		t.Errorf("revision count: got %d, want 2", payload.RevisionCount)
	}
	if payload.ImageDigest != "sha256:testdigest" {
		t.Errorf("image digest: got %q, want %q", payload.ImageDigest, "sha256:testdigest")
	}
}

func TestGitDehydratorCleanWorkspace(t *testing.T) {
	dir := setupGitRepo(t)

	dehydrator := NewGitDehydrator()
	workspace := &Workspace{RootDir: dir, TaskID: "test-task"}
	ctx := context.Background()

	payload, err := dehydrator.Dehydrate(ctx, workspace, DehydrationContext{
		ProcessState: "waiting_for_human",
	})
	if err != nil {
		t.Fatalf("dehydrate: %v", err)
	}

	if len(payload.WorkspacePatch) != 0 {
		t.Errorf("expected empty workspace patch for clean repo, got %d bytes", len(payload.WorkspacePatch))
	}
}

func TestGitDehydratorInvalidDir(t *testing.T) {
	dehydrator := NewGitDehydrator()
	workspace := &Workspace{RootDir: "/nonexistent/path", TaskID: "test-task"}
	ctx := context.Background()

	_, err := dehydrator.Dehydrate(ctx, workspace, DehydrationContext{
		ProcessState: "waiting_for_human",
	})
	if err == nil {
		t.Error("expected error for invalid workspace path")
	}
}

func TestGitDehydratorNilWorkspace(t *testing.T) {
	dehydrator := NewGitDehydrator()
	ctx := context.Background()

	_, err := dehydrator.Dehydrate(ctx, nil, DehydrationContext{
		ProcessState: "waiting_for_human",
	})
	if err == nil {
		t.Error("expected error for nil workspace")
	}
}

func TestImageDigestFromEnv(t *testing.T) {
	t.Run("IMAGE_DIGEST set", func(t *testing.T) {
		t.Setenv("IMAGE_DIGEST", "sha256:primary")
		got := ImageDigestFromEnv()
		if got != "sha256:primary" {
			t.Errorf("got %q, want %q", got, "sha256:primary")
		}
	})

	t.Run("IMAGE_DIGEST not set", func(t *testing.T) {
		t.Setenv("IMAGE_DIGEST", "")
		got := ImageDigestFromEnv()
		if got != "" {
			t.Errorf("got %q, want empty", got)
		}
	})
}
