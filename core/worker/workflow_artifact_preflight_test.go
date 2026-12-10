package worker

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
)

const artifactPreflightGraph = `process: {name: opaque}
initial: entry
states:
 - {name: entry, executor_action: compose}
 - name: artifact
   executor_action: compose
   outputs: [{name: result, path: .weft/artifacts/output.md}]
   artifact_hook: {version: 1, handler: opaque}
 - {name: bypass, executor_action: compose}
 - {name: done, terminal: true, terminal_kind: success}
transitions:
 - {from: entry, to: [artifact, bypass]}
 - {from: artifact, to: [done]}
 - {from: bypass, to: [done]}
gate_bindings:
 - {transition: {from: artifact, to: done}, gate: lint, auto: true}
gates: {lint: {}}
`

type preflightBackend struct {
	wfMockBackend
	states []string
}

func (b *preflightBackend) EnterWorkflowState(_ context.Context, _, _, state string) error {
	b.states = append(b.states, state)
	return nil
}

func preflightRunner(t *testing.T, raw, start string) (*WorkflowRunner, *executor.TaskLease, *preflightBackend, *reviewPromptObserver, *int, *artifactRunState) {
	t.Helper()
	run := fixtureRun("token", "generation")
	run.Placement = "adhoc"
	lease := &executor.TaskLease{Run: run, TaskID: "task", ExecutionID: "executor", LeaseToken: "token", LeaseGeneration: "generation", RequiredEngine: "fixture", TaskSpec: json.RawMessage(`{"task":{}}`), Workflow: &executor.WorkflowSpec{ProcessYAML: raw, StartState: start, TargetState: "done"}, Contract: executor.TaskContract{ExecutionSettingsVersion: 1, ExecutorDefaults: executor.ExecutionSettingsSnapshot{"fixture": {Adapter: "fixture"}}}}
	record := &artifactRunState{c: executor.RunStateContext{Run: run, ExecutionID: "executor", AuthorRef: "executor", Subject: executor.RunStateSubject{TaskRef: "task"}, Workflow: executor.RunStateWorkflow{SHA256: "sha"}}}
	backend, gates := &preflightBackend{}, &reviewPromptObserver{}
	calls := new(int)
	w := NewWorkflowRunner(backend, func(string) (executor.RuntimeEngine, error) {
		*calls++
		return &wfMockEngine{output: gate.StageOutput{Data: "ordinary output"}}, nil
	}, &wfMockProvisioner{rootDir: t.TempDir()}, gates)
	w.executionSettingsVersion, w.runStates = 1, record
	return w, lease, backend, gates, calls, record
}

func TestAdhocArtifactPreflightRequiredStages(t *testing.T) {
	if !executor.ArtifactPlatformSupported {
		t.Skip("requires the artifact collector platform")
	}
	for _, start := range []string{"artifact", "entry"} {
		t.Run(start, func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())
			t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", t.TempDir())
			// Removing the bypass makes the output stage unavoidable from entry.
			raw := strings.ReplaceAll(artifactPreflightGraph, "to: [artifact, bypass]", "to: [artifact]")
			w, lease, backend, gates, calls, record := preflightRunner(t, raw, start)
			err := w.RunWorkflow(t.Context(), lease)
			var failure *executor.ArtifactError
			if !errors.As(err, &failure) || failure.Reason != "ARTIFACT_HOOK_UNAVAILABLE" {
				t.Fatalf("required-stage preflight refusal: %v", err)
			}
			if *calls != 0 || gates.calls != 0 || len(backend.states) != 0 || len(record.s.StageVisits) != 0 {
				t.Fatalf("preflight occurred after effects: factories=%d observers=%d states=%v visits=%v", *calls, gates.calls, backend.states, record.s.StageVisits)
			}
			if len(backend.escalateCalls) != 1 || len(backend.completeCalls) != 0 || len(backend.failCalls) != 0 {
				t.Fatalf("not one escalation: %+v", backend)
			}
		})
	}
}

func TestAdhocArtifactAmbiguousEntryBeforeEngine(t *testing.T) {
	if !executor.ArtifactPlatformSupported {
		t.Skip("requires the artifact collector platform")
	}
	t.Setenv("HOME", t.TempDir())
	t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", t.TempDir())
	w, lease, backend, _, calls, record := preflightRunner(t, artifactPreflightGraph, "entry")
	err := w.RunWorkflow(t.Context(), lease)
	var failure *executor.ArtifactError
	if !errors.As(err, &failure) || failure.Reason != "ARTIFACT_HOOK_UNAVAILABLE" {
		t.Fatalf("entry did not fail with typed hook reason: %v", err)
	}
	if *calls != 1 || len(record.s.StageVisits) != 1 || record.s.StageVisits[0].Stage != "entry" || record.s.StageVisits[0].Status != "complete" {
		t.Fatalf("want only earlier ordinary stage, factories=%d visits=%+v", *calls, record.s.StageVisits)
	}
	if len(backend.escalateCalls) != 1 || len(backend.completeCalls) != 0 || len(backend.failCalls) != 0 {
		t.Fatalf("not one entry escalation: %+v", backend)
	}
}

type unavailablePreflightHooks struct{ err error }

func TestAdhocArtifactOptionalBypassCompletes(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", t.TempDir())
	raw := strings.ReplaceAll(artifactPreflightGraph, "to: [artifact, bypass]", "to: [bypass, artifact]")
	raw = strings.SplitN(raw, "gate_bindings:", 2)[0]
	w, lease, backend, _, calls, record := preflightRunner(t, raw, "entry")
	if err := w.RunWorkflow(t.Context(), lease); err != nil {
		t.Fatal(err)
	}
	if *calls != 2 || len(record.s.StageVisits) != 2 || record.s.StageVisits[1].Stage != "bypass" || len(backend.completeCalls) != 1 {
		t.Fatalf("bypass did not complete: calls=%d visits=%+v complete=%v", *calls, record.s.StageVisits, backend.completeCalls)
	}
}

func (h *unavailablePreflightHooks) Contract(context.Context) error { return h.err }
func (*unavailablePreflightHooks) Invoke(context.Context, executor.ArtifactRequest) (executor.ArtifactAck, error) {
	panic("unavailable hook must never be invoked")
}

func TestAdhocArtifactPreflightUnavailableContracts(t *testing.T) {
	if !executor.ArtifactPlatformSupported {
		t.Skip("requires the artifact collector platform")
	}
	for _, tc := range []struct {
		name, reason string
		hooks        executor.ArtifactHooks
	}{
		{"typed nil", "ARTIFACT_HOOK_UNAVAILABLE", (*unavailablePreflightHooks)(nil)},
		{"contract failure", "ARTIFACT_HOOK_UNAVAILABLE", &unavailablePreflightHooks{errors.New("contract offline")}},
		{"typed version", "ARTIFACT_HOOK_VERSION_UNSUPPORTED", &unavailablePreflightHooks{executor.ArtifactFailure("ARTIFACT_HOOK_VERSION_UNSUPPORTED", nil)}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())
			t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", t.TempDir())
			w, lease, backend, gates, calls, _ := preflightRunner(t, artifactPreflightGraph, "artifact")
			w.artifactHooks = tc.hooks
			err := w.RunWorkflow(t.Context(), lease)
			var typed *executor.ArtifactError
			if !errors.As(err, &typed) || typed.Reason != tc.reason || *calls != 0 || gates.calls != 0 || len(backend.escalateCalls) != 1 {
				t.Fatalf("contract refusal=%v factories=%d observers=%d escalations=%d", err, *calls, gates.calls, len(backend.escalateCalls))
			}
		})
	}
}
