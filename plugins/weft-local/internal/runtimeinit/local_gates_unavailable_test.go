package runtimeinit

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"wefthq.dev/weft/core/gate"
	"wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/internal/pluginruntime"
	"wefthq.dev/weft/internal/process"
)

func TestOptInWithoutProvider(t *testing.T) {
	root := t.TempDir()
	for _, args := range [][]string{{"init"}, {"-c", "user.name=test", "-c", "user.email=test@example.com", "commit", "--allow-empty", "-m", "init"}} {
		cmd := exec.Command("git", args...)
		cmd.Dir = root
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%s %v", out, err)
		}
	}
	if err := os.WriteFile(filepath.Join(root, "change.go"), []byte("package change"), 0600); err != nil {
		t.Fatal(err)
	}
	fn, err := initLocalGates(pluginruntime.LocalGateConfig{ProjectRoot: root, ProcessDefinition: &process.ProcessDefinition{Gates: map[string]process.GateConfig{"acceptance_check": {Stochastic: []process.StochasticProvider{{}}}}}})
	if err != nil {
		t.Fatal(err)
	}
	result, handled, err := fn(context.Background(), "acceptance_check", worker.WorkflowGateInput{Root: root, Acceptance: "the API returns 200 on success"})
	if !handled || result != nil || gate.ClassifyEvaluationError(context.Background(), err) != "provider_unavailable" {
		t.Fatalf("result=%+v handled=%v error=%v", result, handled, err)
	}
}
