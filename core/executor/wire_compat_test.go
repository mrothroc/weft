package executor

import (
	"encoding/json"
	"sort"
	"strings"
	"testing"
	"time"
)

// TestTaskContract_WireTags_Stable pins the exact JSON field set serialized
// for a fully-populated TaskContract. TaskContract is the wire form carried on
// the host<->plugin worker-lease envelope (daemonproto.WorkerLeaseResult.Contract
// json:"contract"), so renaming or dropping any of these tags is a wire break
// for existing worker leases and any cloud plugin that consumes them. This
// test is the regression guard that the provider-vocabulary neutralization did
// not move a single wire field.
func TestTaskContract_WireTags_Stable(t *testing.T) {
	runTimeout := 2 * time.Minute
	contract := TaskContract{
		ExecutionTimeout:    10 * time.Minute,
		RunExecutionTimeout: &runTimeout,
		RevisionBudget:      3,
		GateNames:           []string{"structural"},
		WorkspaceMode:       "tarball",
		RepoURL:             "https://example.test/repo",
		Branch:              "main",
		WorkspaceURI:        "store://bucket/ws.tar",
		WorkspaceSHA256:     "abc123",
		Model:               "test-model",
		ResumeFrom:          "checkpoint-1",
		WorktreePath:        "/tmp/wt",
		PatchURI:            "store://bucket/p.diff",
		PatchSHA256:         "def456",
		PatchEvidenceMode:   "required",
		CompletionContract:  "vcs_mutation",
	}

	data, err := json.Marshal(contract)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}

	var got map[string]json.RawMessage
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatalf("unmarshal to map: %v", err)
	}

	want := []string{
		"execution_timeout", "run_execution_timeout", "revision_budget", "gate_names", "workspace_mode",
		"repo_url", "branch", "workspace_uri", "workspace_sha256", "model",
		"resume_from", "worktree_path", "patch_uri", "patch_sha256",
		"patch_evidence_mode", "completion_contract",
	}

	gotKeys := make([]string, 0, len(got))
	for k := range got {
		gotKeys = append(gotKeys, k)
	}
	sort.Strings(gotKeys)
	sort.Strings(want)

	if strings.Join(gotKeys, ",") != strings.Join(want, ",") {
		t.Fatalf("TaskContract wire tags drifted.\n got:  %v\n want: %v", gotKeys, want)
	}
}

// TestTaskContract_PatchEvidenceModeJSON is the decode guard for the
// provider-vocabulary neutralization that renamed the field PatchPolicy ->
// PatchEvidenceMode and its wire tag patch_policy -> patch_evidence_mode. It
// asserts the field marshals under the neutral tag (never the old provider tag)
// and decodes back off the neutral wire.
func TestTaskContract_PatchEvidenceModeJSON(t *testing.T) {
	data, err := json.Marshal(TaskContract{PatchEvidenceMode: "required"})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	raw := string(data)
	if !strings.Contains(raw, `"patch_evidence_mode":"required"`) {
		t.Errorf("expected patch_evidence_mode tag in %s", raw)
	}
	if strings.Contains(raw, "patch_policy") {
		t.Errorf("old provider tag patch_policy must not appear in %s", raw)
	}

	var decoded TaskContract
	if err := json.Unmarshal([]byte(`{"patch_evidence_mode":"optional"}`), &decoded); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if decoded.PatchEvidenceMode != "optional" {
		t.Errorf("PatchEvidenceMode = %q, want optional", decoded.PatchEvidenceMode)
	}
}

// TestTaskLease_TaskToken_NotSerialized verifies that the task-scoped
// credential (TaskToken) keeps its json:"-" wire-invisibility: the secret must never
// appear in the serialized lease (no persistence in checkpoints, no leak into
// logs/UI), and it must not survive a JSON round-trip. The on-wire token lives
// only on the adapter struct (daemonproto.WorkerLeaseResult, json:"task_token").
func TestTaskLease_TaskToken_NotSerialized(t *testing.T) {
	const secret = "task-token-secret-xyz"
	lease := TaskLease{
		LeaseToken: "lt-1",
		TaskID:     "task-1",
		TaskSpec:   json.RawMessage(`{}`),
		TaskToken:  secret,
	}

	data, err := json.Marshal(lease)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	raw := string(data)

	if strings.Contains(raw, secret) {
		t.Errorf("TaskToken secret leaked into serialized lease: %s", raw)
	}
	for _, banned := range []string{"task_token", "TaskToken"} {
		if strings.Contains(raw, banned) {
			t.Errorf("lease JSON must not carry a token field; found %q in %s", banned, raw)
		}
	}

	var decoded TaskLease
	if err := json.Unmarshal(data, &decoded); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if decoded.TaskToken != "" {
		t.Errorf("TaskToken survived JSON round-trip = %q, want empty (json:\"-\")", decoded.TaskToken)
	}
}
