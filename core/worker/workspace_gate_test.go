package worker

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
)

func TestWorkspaceGateEvidenceRequiresProvisionedRoot(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	for _, ws := range []*executor.Workspace{nil, {}} {
		calls := 0
		underlying := &wfMockGateRunner{fn: func(context.Context, []string, gate.StageOutput) (*gate.RunResult, error) {
			calls++
			return &gate.RunResult{Accepted: true}, nil
		}}
		runner := workspaceGateRunner{runner: underlying, workspace: &leaseWorkspaceProvisioner{workspace: ws}}
		if _, err := runner.RunGates(t.Context(), []string{"check"}, gate.StageOutput{Data: "source fallback"}); err == nil || calls != 0 {
			t.Fatalf("missing root evaluated: calls=%d err=%v", calls, err)
		}
	}
}

func TestWorkspaceGateEvidencePreservesArtifactAndStage(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	root := t.TempDir()
	artifact := map[string]any{"output": "engine result"}
	original := gate.StageOutput{Stage: "execute", Data: artifact, Artifacts: []string{"produced-file"}}
	underlying := &wfMockGateRunner{fn: func(_ context.Context, names []string, output gate.StageOutput) (*gate.RunResult, error) {
		input, ok := output.Data.(WorkflowGateInput)
		if !ok || input.Root != root || input.TaskID != "task" || input.Title != "title" || input.Acceptance != "success block" || !reflect.DeepEqual(input.Artifact, artifact) {
			t.Fatalf("rooted evidence: %#v", output.Data)
		}
		if output.Stage != original.Stage || !reflect.DeepEqual(output.Artifacts, original.Artifacts) || !reflect.DeepEqual(names, []string{"check"}) {
			t.Fatalf("stage metadata lost: %#v", output)
		}
		return &gate.RunResult{Accepted: true}, nil
	}}
	runner := workspaceGateRunner{runner: underlying, workspace: &leaseWorkspaceProvisioner{workspace: &executor.Workspace{RootDir: root}}, input: WorkflowGateInput{TaskID: "task", Title: "title", Acceptance: "success block"}}
	if _, err := runner.RunGates(t.Context(), []string{"check"}, original); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(original.Data, artifact) {
		t.Fatal("engine output mutated")
	}
}

func TestCheckpointGateEvidenceRequiresRoot(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	for _, cp := range []*executor.GateCheckpoint{nil, {}} {
		if _, err := checkpointGateInput(cp); err == nil {
			t.Fatal("checkpoint evidence admitted without a workspace root")
		}
	}
}

func TestManagedFlatGateEvidenceWithoutWorkflowRunner(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	if runtime.GOOS == "windows" {
		t.Skip("cross-process worktree locking requires unix")
	}
	repo := filepath.Join(t.TempDir(), "repo")
	initGitRepo(t, repo)
	if out, err := exec.Command("git", "-C", repo, "-c", "user.name=Test", "-c", "user.email=test@example.invalid", "-c", "commit.gpgsign=false", "commit", "--allow-empty", "-m", "initial").CombinedOutput(); err != nil {
		t.Fatalf("commit: %v\n%s", err, out)
	}
	base := filepath.Join(t.TempDir(), "managed")
	provisioner, err := executor.NewManagedWorktreeProvisioner(executor.ManagedWorktreeConfig{BaseDir: base})
	if err != nil {
		t.Fatal(err)
	}
	ref := executor.LeaseRef{Token: "flat-token", Generation: "flat-generation"}
	now := time.Now().UTC()
	leaser := &observationRenewer{reply: LeaseRenewal{Lease: ref, ServerTime: now, ExpiresAt: now.Add(time.Minute)}}
	calls := 0
	gates := &wfMockGateRunner{fn: func(_ context.Context, _ []string, output gate.StageOutput) (*gate.RunResult, error) {
		calls++
		input, ok := output.Data.(WorkflowGateInput)
		if !ok || input.TaskID != "flat-task" || input.Title != "Flat title" || input.Description != "Flat description" || input.Artifact != "flat artifact" {
			t.Fatalf("flat gate evidence: %#v", output.Data)
		}
		canonicalBase, err := filepath.EvalSymlinks(base)
		if err != nil {
			t.Fatal(err)
		}
		rel, err := filepath.Rel(canonicalBase, input.Root)
		if err != nil || !filepath.IsLocal(rel) || rel == "." || input.Root == repo {
			t.Fatalf("gate root %q is not a managed workspace under %q: %v", input.Root, canonicalBase, err)
		}
		if _, err := os.Stat(input.Root); err != nil {
			t.Fatalf("gate root unavailable: %v", err)
		}
		return &gate.RunResult{Accepted: true}, nil
	}}
	backend := &wfMockBackend{}
	loop := NewWorkerLoop(leaser, backend, nil, func(string) (executor.RuntimeEngine, error) {
		return &wfMockEngine{output: gate.StageOutput{Data: "flat artifact"}}, nil
	}, provisioner, gates, WorkerIdentity{}, 1, time.Second, time.Second)
	loop.workflowRunner = nil
	loop.runs.cadence = time.Second
	lease := &executor.TaskLease{Run: fixtureRun(ref.Token, ref.Generation), TaskID: "flat-task", LeaseToken: ref.Token, LeaseGeneration: ref.Generation, LeaseTimeout: time.Minute,
		TaskSpec: []byte(`{"task":{"title":"Flat title","description":"Flat description"}}`), Contract: executor.TaskContract{RepoURL: repo}}
	err = loop.runTask(t.Context(), lease)
	var recovery *executor.WorkspaceResultRecoveryError
	if !errors.As(err, &recovery) || calls != 0 {
		t.Errorf("managed flat input builder missing: want typed recovery before evaluation, got err=%v gate_calls=%d", err, calls)
	}
	if len(backend.completeCalls) != 0 || len(backend.failCalls) != 0 || len(backend.escalateCalls) != 0 || len(backend.auditRecords) != 0 {
		t.Errorf("missing input builder produced terminal/audit effects: %+v", backend)
	}
}

func TestNilWorkflowGateInputBuilderIsNilSafe(t *testing.T) {
	var runner *WorkflowRunner
	input := runner.buildWorkflowGateInput(&executor.TaskLease{TaskID: "fixture", TaskSpec: []byte(`{"task":{"title":"Title"}}`)}, "root")
	if input.TaskID != "fixture" || input.Title != "Title" || input.Root != "root" {
		t.Fatalf("nil-safe default extractor lost fields: %+v", input)
	}
}
