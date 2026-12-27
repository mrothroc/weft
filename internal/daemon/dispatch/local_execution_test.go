//go:build unix

package dispatch_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/process"
	"wefthq.dev/weft/internal/daemon/dispatch"
)

type overridePoolEnqueuer struct{ *collaborators }

func (overridePoolEnqueuer) ValidateExecutionContract(_ context.Context, r dispatch.EnqueueRequest) error {
	return dispatch.ValidatePoolExecutionSupport(r, 1, 1, 1, 1)
}

func TestPoolLocalExecutionFreezesOverrides(t *testing.T) {
	def := frozenPoolWorkflow(t, "stages: {alpha: {options: {effort: high}}, beta: {engine: reviewer, model: special}}")
	if a := def.States["alpha"].Execution; a == nil || a.Options["effort"] != "high" {
		t.Fatal("lost frozen effort")
	}
}

func TestPoolLocalExecutionEngineAndModelOnly(t *testing.T) {
	def := frozenPoolWorkflow(t, "stages: {beta: {engine: reviewer, model: special}}")
	if def.States["alpha"].Execution != nil || len(def.States["beta"].Execution.Options) != 0 {
		t.Fatal("expected only engine and model on beta")
	}
}

func frozenPoolWorkflow(t *testing.T, local string) *process.ProcessDefinition {
	t.Helper()
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, ".weft"), 0700); err != nil {
		t.Fatal(err)
	}
	base := poolExecutionWorkflow("")
	for path, body := range map[string]string{"process.yaml": base, "execution.local.yaml": local} {
		if err := os.WriteFile(filepath.Join(root, ".weft", path), []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	c := &collaborators{}
	deps := dispatch.Deps{ProjectRoot: root, ProcessResolver: executionResolver(t, root, ""), Enqueuer: capablePoolEnqueuer{c}, WorkSessionBeginner: c, TaskCreator: poolExecutionTaskCreator{c}}
	input := dispatch.EnqueueInput{AdmissionKey: "pool-settings", Prompt: "fixture", ProjectID: "project", Executor: "engine", Workflow: "simple-pipeline"}
	cfg := dispatch.ConfigSnapshot{ExecutorDefaults: executor.ExecutionSettingsSnapshot{
		"engine": {Adapter: "codex", Model: "base"}, "reviewer": {Adapter: "codex", Model: "default"},
	}}
	if _, err := dispatch.NewService(deps).PrepareEnqueue(t.Context(), input, cfg); err == nil || !strings.Contains(err.Error(), executor.ExecutionContractUnsupported) || len(c.requests) > 0 {
		t.Fatalf("legacy provider must refuse before enqueue: %v", err)
	}
	deps.Enqueuer = overridePoolEnqueuer{c}
	p, err := dispatch.NewService(deps).PrepareEnqueue(t.Context(), input, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer p.FinalizeSession(t.Context())
	if err = os.Remove(filepath.Join(root, ".weft", "execution.local.yaml")); err != nil {
		t.Fatal(err)
	}
	if _, err = p.Submit(t.Context()); err != nil {
		t.Fatal(err)
	}
	if len(c.requests) != 1 {
		t.Fatalf("requests=%d", len(c.requests))
	}
	replay, err := dispatch.NewService(deps).PrepareEnqueue(t.Context(), input, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer replay.FinalizeSession(t.Context())
	if _, err = replay.Submit(t.Context()); err != nil || len(c.requests) != 1 {
		t.Fatalf("replay resubmitted or refused: %v", err)
	}
	data, err := json.Marshal(c.requests[0])
	if err != nil {
		t.Fatal(err)
	}
	var req dispatch.EnqueueRequest
	if err = json.Unmarshal(data, &req); err != nil {
		t.Fatal(err)
	}
	if _, err = dispatch.LocalQueueSpecFromRequest(req); err != nil {
		t.Fatal(err)
	}
	if req.Contract.ExecutionSettingsVersion != 2 || req.Workflow.ProcessYAML != base {
		t.Fatal("lost source or settings version")
	}
	def, err := req.Workflow.EffectiveDefinition()
	if err != nil {
		t.Fatal(err)
	}
	b := def.States["beta"].Execution
	if b == nil || b.Engine != "reviewer" || b.Model != "special" {
		t.Fatal("lost frozen settings")
	}
	req.Workflow.StageOverrides = nil
	if err = dispatch.CheckPoolExecutionRequest(req); err == nil {
		t.Fatal("accepted stripped v2 request")
	}
	return def
}
