package pluginserver

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
	"wefthq.dev/weft/core/plugin/transport"
	"wefthq.dev/weft/core/worker"

	"wefthq.dev/weft/internal/plugin"
	"wefthq.dev/weft/plugins/weft-local/runtimegates"
)

type reasonOnlyCatalogGate struct{}

func (reasonOnlyCatalogGate) Name() string        { return "fixture" }
func (reasonOnlyCatalogGate) Type() gate.GateType { return gate.Deterministic }
func (reasonOnlyCatalogGate) Check(context.Context, gate.StageOutput) (gate.GateResult, error) {
	return gate.GateResult{Reason: "missing evidence"}, nil
}

func TestCatalogGateReasonResponse(t *testing.T) {
	handler := gatesEvaluateHandler(map[string]gate.Gate{"fixture": reasonOnlyCatalogGate{}})
	raw, err := handler(t.Context(), []byte(`{"gate_name":"fixture","evidence_json":"{}"}`))
	if err != nil {
		t.Fatal(err)
	}
	if got, want := string(raw), `{"passed":false,"gate_name":"fixture","gate_type":"deterministic","reason":"missing evidence","violations":[]}`; got != want {
		t.Fatalf("catalog verdict = %s, want %s", got, want)
	}
}

func TestVerificationTimeoutSurvivesCatalog(t *testing.T) {
	root := t.TempDir()
	t.Setenv("PATH", root)
	if err := os.WriteFile(filepath.Join(root, "go.mod"), []byte("module fixture\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "go"), []byte("#!/bin/sh\nif [ \"$1\" = test ]; then exec /bin/sleep 10; fi\n"), 0700); err != nil {
		t.Fatal(err)
	}
	expired := make(chan struct{})
	close(expired)
	var attempts int
	ctx := execproc.WithTimeoutSource(t.Context(), func(limit time.Duration) <-chan struct{} {
		if limit == 20*time.Minute {
			attempts++
			return expired
		}
		return nil
	})
	handler := gatesEvaluateHandler(map[string]gate.Gate{"verification": &runtimeGateAdapter{name: "verification", projectRoot: root, runner: runtimegates.NewVerificationGateRunner(root)}})
	raw, err := handler(ctx, []byte(`{"gate_name":"verification","evidence_json":"{}"}`))
	if err != nil {
		t.Fatal(err)
	}
	result, err := plugin.DecodeGateResult("verification", "gates", raw)
	if err != nil || result.Passed || result.EvaluationSkipped || result.Diagnostic != "verification timed out" || attempts != 1 || !strings.Contains(result.Reason, "test command timed out after 20m0s") || !strings.Contains(result.Reason, "go test -timeout=19m0s -count=1 -v ./...") || len(result.Violations) == 0 || len(result.ViolationAnnotations) != len(result.Violations) {
		t.Fatalf("lost timeout (%d attempts) %s %v", attempts, raw, err)
	}
	annotations, err := json.Marshal(result.ViolationAnnotations[0])
	if err != nil || !strings.Contains(string(annotations), "HUMAN_DECISION") {
		t.Fatalf("timeout routing: %s %v", annotations, err)
	}
}

type incompleteGateDrain struct{}

func (incompleteGateDrain) RunLocal(ctx context.Context, _ string, _ gate.StageOutput) (*gate.GateResult, error) {
	drain := executor.AttemptDrainFromContext(ctx)
	if !execproc.HasProcessIdentityProbe(ctx) || !execproc.HasProcessEvidenceCollector(ctx) || drain == nil {
		return nil, os.ErrInvalid
	}
	if err := drain.Register(ctx, "unfinished"); err != nil {
		return nil, err
	}
	return &gate.GateResult{Passed: true}, nil
}

func TestManagedGateRefusesUnconfirmedDrain(t *testing.T) {
	g := runtimeGateAdapter{name: "verification", runner: incompleteGateDrain{}}
	input := worker.WorkflowGateInput{WorkspaceManaged: true, WorkspaceSnapshot: &executor.WorkspaceGateSnapshot{Managed: true}}
	result, err := g.Check(t.Context(), gate.StageOutput{Data: input})
	if err == nil {
		t.Fatal("missing refusal for unconfirmed process drain")
	}
	response := requestErrorResponse("drain", err)
	if result.Passed || response.Error == nil || response.Error.Code != transport.ProtocolCodeForbidden || response.Error.ErrorKind() != transport.GateDrainUnconfirmed {
		t.Fatalf("lost drain evidence: %+v %v", result, err)
	}
}
