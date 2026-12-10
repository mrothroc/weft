package dispatch

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
	"wefthq.dev/weft/core/plugin/transport"
	"wefthq.dev/weft/core/worker"
	iexecutor "wefthq.dev/weft/internal/executor"
	"wefthq.dev/weft/internal/worker/runtimepath"
)

type reviewGateRunner struct{}

func (reviewGateRunner) RunGates(context.Context, []string, gate.StageOutput) (*gate.RunResult, error) {
	return &gate.RunResult{Accepted: true}, nil
}

type reviewRuntimeEngine struct{}

func (reviewRuntimeEngine) Execute(context.Context, executor.TaskLease, *executor.Workspace) (gate.StageOutput, error) {
	return gate.StageOutput{}, nil
}

type reviewCapabilities struct{}

func (reviewCapabilities) GateRunner() executor.GateRunnerIface { return reviewGateRunner{} }
func (reviewCapabilities) PromptExtractor() worker.PromptContextExtractor {
	return worker.DefaultPromptContextExtractor()
}
func (reviewCapabilities) Workflow(executor.TaskSource, worker.EngineFactory, executor.Provisioner) *worker.WorkflowRunner {
	return nil
}

func reviewRoot(t *testing.T) string {
	t.Helper()
	resolved, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return resolved
}

type reviewEngine struct{}

func (reviewEngine) Execute(context.Context, string, *iexecutor.Quest) (<-chan iexecutor.Event, error) {
	return nil, nil
}

// reviewRegistry registers one engine named "fixture" so the model/engine hint
// can match it.
func reviewRegistry(t *testing.T) *iexecutor.ExecutorRegistry {
	t.Helper()
	registry := iexecutor.NewExecutorRegistry()
	registry.RegisterAdapter("fixture", func(iexecutor.ExecutorConfig) (iexecutor.Executor, error) { return reviewEngine{}, nil })
	if err := registry.LoadFromConfig([]iexecutor.ExecutorConfig{{Name: "fixture", Adapter: "fixture", MaxConcurrent: 1}}); err != nil {
		t.Fatal(err)
	}
	return registry
}

// TestReviewDispatchDigestExcludesAdmissionKey pins that the ad hoc dispatch
// digest excludes the producer admission key, like the pool path already does.
func TestReviewDispatchDigestExcludesAdmissionKey(t *testing.T) {
	s := &Service{deps: Deps{ProjectRoot: reviewRoot(t)}}
	digest := func(queue, key, prompt string, input any) string {
		t.Helper()
		c, err := s.admissionIdentity("enqueue", queue, key, input, ConfigSnapshot{})
		if err != nil {
			t.Fatal(err)
		}
		return c.Digest
	}
	adhoc := func(key, prompt string) string {
		t.Helper()
		return digest("adhoc", key, prompt, DispatchInput{Placement: "adhoc", EnqueueInput: EnqueueInput{Prompt: prompt, Executor: "x", AdmissionKey: key}})
	}
	if adhoc("key-a", "same") != adhoc("key-b", "same") {
		t.Fatal("ad hoc dispatch digest includes the producer admission key")
	}
	if adhoc("key-a", "same") == adhoc("key-a", "other") {
		t.Fatal("control: a differing prompt must change the digest")
	}
	pool := func(key string) string {
		t.Helper()
		return digest("pool", key, "same", EnqueueInput{Prompt: "same", Executor: "x", AdmissionKey: key})
	}
	if pool("key-a") != pool("key-b") {
		t.Fatal("control: a pool EnqueueInput pair differing only in key must share a digest")
	}
}

// TestReviewAdhocDispatchResolvesModel pins that ad hoc preparation resolves a
// model alias and rejects an unknown model, like pool placement.
func TestReviewAdhocDispatchResolvesModel(t *testing.T) {
	s := NewService(Deps{
		ProjectRoot:  reviewRoot(t),
		ModelCatalog: func(context.Context) ([]string, error) { return []string{"provider/model-a"}, nil },
		Adhoc: &AdhocDeps{RuntimeInputs: runtimepath.Capture(),
			Capabilities:  reviewCapabilities{},
			EngineFactory: func(string) (executor.RuntimeEngine, error) { return reviewRuntimeEngine{}, nil },
			LeaseTiming:   &AdhocLeaseTiming{TTL: time.Minute, RenewalCadence: 10 * time.Second},
		},
	})
	in := DispatchInput{Placement: "adhoc", EnqueueInput: EnqueueInput{Prompt: "fixture", Executor: "x", Model: "model-a"}}
	p, err := s.PrepareDispatch(t.Context(), in, ConfigSnapshot{})
	if err != nil {
		t.Fatal(err)
	}
	if p.input.Model != "provider/model-a" {
		t.Fatalf("ad hoc model = %q, want provider/model-a", p.input.Model)
	}
	in.Model = "unknown-model"
	if _, err := s.PrepareDispatch(t.Context(), in, ConfigSnapshot{}); err == nil {
		t.Fatal("ad hoc dispatch admitted an unknown model")
	}
}

// TestReviewAdhocDispatchModelEngineHint pins that the ad hoc path shares the
// pool path's model/engine hint, keyed on the raw requested executor.
func TestReviewAdhocDispatchModelEngineHint(t *testing.T) {
	s := NewService(Deps{
		ProjectRoot: reviewRoot(t),
		Registry:    reviewRegistry(t),
		Enqueuer:    new(admissionQueue),
		Adhoc: &AdhocDeps{RuntimeInputs: runtimepath.Capture(),
			Capabilities:  reviewCapabilities{},
			EngineFactory: func(string) (executor.RuntimeEngine, error) { return reviewRuntimeEngine{}, nil },
			LeaseTiming:   &AdhocLeaseTiming{TTL: time.Minute, RenewalCadence: 10 * time.Second},
		},
	})
	adhoc := DispatchInput{Placement: "adhoc", EnqueueInput: EnqueueInput{Prompt: "fixture", Executor: "", Model: "fixture"}}
	_, err := s.PrepareDispatch(t.Context(), adhoc, ConfigSnapshot{})
	if err == nil || !strings.Contains(err.Error(), `did you mean executor="fixture"`) {
		t.Fatalf("ad hoc dispatch lost the engine-name hint: %v", err)
	}
	adhoc.Model = "FIXTURE"
	if _, err := s.PrepareDispatch(t.Context(), adhoc, ConfigSnapshot{}); err == nil || !strings.Contains(err.Error(), "looks like an engine name") {
		t.Fatalf("ad hoc engine-name hint is case-sensitive: %v", err)
	}
	_, enqueueErr := s.PrepareEnqueue(t.Context(), EnqueueInput{TaskID: "task", Executor: "", Model: "fixture"}, ConfigSnapshot{})
	if enqueueErr == nil || enqueueErr.Error() != err.Error() {
		t.Fatalf("pool and ad hoc hints differ: pool=%v", enqueueErr)
	}
}

// TestReviewClassifyWorkflowStartStateTypedNil pins that a wrapped typed-nil
// *transport.ProtocolError is classified as unmapped instead of panicking on a
// nil details map.
func TestReviewClassifyWorkflowStartStateTypedNil(t *testing.T) {
	defer func() {
		if r := recover(); r != nil {
			t.Fatalf("ClassifyWorkflowStartStateError panicked on a typed-nil protocol error: %v", r)
		}
	}()
	err := fmt.Errorf("wrapped: %w", (*transport.ProtocolError)(nil))
	outcome, ok := ClassifyWorkflowStartStateError(err)
	if outcome != WorkflowStartMapped || ok {
		t.Fatalf("typed-nil classification = (%v, %t), want (mapped, false)", outcome, ok)
	}
}
