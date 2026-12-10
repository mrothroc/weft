package worker

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
	"wefthq.dev/weft/core/process"
)

type artifactRunState struct {
	executor.RunStateStore
	c       executor.RunStateContext
	s       executor.RunState
	started bool
}

func (s *artifactRunState) ExecutionContext(context.Context) (executor.RunStateContext, error) {
	return s.c, nil
}
func (s *artifactRunState) Load(context.Context, string) (executor.RunState, error) {
	if !s.started {
		return s.s, executor.ErrRunStateNotFound
	}
	return s.s, nil
}
func (s *artifactRunState) Apply(_ context.Context, _ uint64, m executor.RunStateMutation) (executor.RunStateReceipt, error) {
	s.started = true
	s.s.Revision++
	switch m.Kind {
	case "begin_visit":
		s.s.StageVisits = append(s.s.StageVisits, executor.RunStateVisit{Number: uint64(len(s.s.StageVisits) + 1), Stage: m.Stage, Status: "in_flight"})
	case "complete_visit":
		v := &s.s.StageVisits[len(s.s.StageVisits)-1]
		v.Status = "complete"
		v.Output = m.Output
	}
	return executor.RunStateReceipt{Revision: s.s.Revision}, nil
}

type artifactRunEngine struct {
	write    bool
	calls    int
	returned *bool
}

func (e *artifactRunEngine) Execute(_ context.Context, lease executor.TaskLease, ws *executor.Workspace) (out gate.StageOutput, err error) {
	e.calls++
	if !json.Valid(lease.TaskSpec) {
		return gate.StageOutput{}, errors.New("artifact instructions broke the task payload JSON")
	}
	defer func() {
		if e.write {
			err = os.WriteFile(filepath.Join(ws.RootDir, ".weft/artifacts/output.md"), []byte("joined engine output"), 0600)
		}
		*e.returned = true
	}()
	return gate.StageOutput{Data: "original"}, nil
}

type afterExitHooks struct {
	artifactHookFixture
	returned *bool
	t        *testing.T
}

func (h *afterExitHooks) Invoke(ctx context.Context, r executor.ArtifactRequest) (executor.ArtifactAck, error) {
	if r.Phase == "publish" && !*h.returned {
		h.t.Fatal("published before Execute returned")
	}
	return h.artifactHookFixture.Invoke(ctx, r)
}
func TestArtifactWorkflowAfterExitAndClosedFailures(t *testing.T) {
	if !executor.ArtifactPlatformSupported {
		t.Skip("collector support is limited to Linux and Darwin")
	}
	t.Setenv("HOME", t.TempDir())
	t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", t.TempDir())
	raw := `process: {name: opaque}
initial: alpha
states:
 - name: alpha
   executor_action: compose
   outputs: [{name: opaque, path: .weft/artifacts/output.md}]
   artifact_hook: {version: 1, handler: opaque}
 - {name: omega, terminal: true, terminal_kind: success}
transitions:
 - {from: alpha, to: [omega]}
`
	type artifactCase struct {
		name, reason                   string
		write, missing, fail, mismatch bool
	}
	// Both placements run declared output stages through the same hook path.
	for _, placement := range []string{"adhoc", "pool"} {
		for _, tc := range []artifactCase{{name: "success", write: true}, {name: "missing-artifact", reason: "ARTIFACT_MISSING"}, {name: "missing-hook", missing: true, reason: "ARTIFACT_HOOK_UNAVAILABLE"}, {name: "hook-failed", fail: true, write: true, reason: "ARTIFACT_HOOK_FAILED"}, {name: "ack-mismatch", mismatch: true, write: true, reason: "ARTIFACT_ACK_MISMATCH"}} {
			t.Run(placement+"/"+tc.name, func(t *testing.T) {
				root := t.TempDir()
				returned := false
				engine := &artifactRunEngine{write: tc.write, returned: &returned}
				hooks := &afterExitHooks{artifactHookFixture: artifactHookFixture{fail: tc.fail, mismatch: tc.mismatch}, returned: &returned, t: t}
				run := executor.RunBinding{RunID: "opaque-run", Attempt: 1, DispatchedAt: time.Now().UTC(), Placement: placement, Lease: executor.LeaseRef{Token: "token", Generation: "generation"}}
				lease := &executor.TaskLease{Run: run, TaskID: "task", TaskSpec: json.RawMessage(`{"task":{"title":"opaque payload","description":"preserve me"},"custom":"retained"}`), ExecutionID: "executor", LeaseToken: "token", LeaseGeneration: "generation", RequiredEngine: "fixture", Workflow: &executor.WorkflowSpec{ProcessYAML: raw}, Contract: executor.TaskContract{ExecutionSettingsVersion: 1, ExecutorDefaults: executor.ExecutionSettingsSnapshot{"fixture": {Adapter: "fixture"}}}}
				state := &artifactRunState{c: executor.RunStateContext{Run: run, ExecutionID: "executor", AuthorRef: "executor", Subject: executor.RunStateSubject{TaskRef: "task"}, Workflow: executor.RunStateWorkflow{SHA256: "sha"}}}
				backend := &wfMockBackend{}
				w := NewWorkflowRunner(backend, func(string) (executor.RuntimeEngine, error) { return engine, nil }, &wfMockProvisioner{rootDir: root}, nil)
				w.executionSettingsVersion = 1
				w.runStates = state
				if !tc.missing {
					w.artifactHooks = hooks
				}
				err := w.RunWorkflow(context.Background(), lease)
				if tc.reason != "" {
					if err == nil || !strings.Contains(err.Error(), tc.reason) {
						t.Fatalf("want %s got %v", tc.reason, err)
					}
					if len(backend.completeCalls) != 0 {
						t.Fatal("advanced after failed artifacts")
					}
					if tc.missing && engine.calls != 0 {
						t.Fatal("engine ran without hook")
					}
				} else {
					if err != nil {
						t.Fatal(err)
					}
					if len(backend.completeCalls) != 1 || hooks.published != 1 {
						t.Fatal("no completion")
					}
					if len(state.s.StageVisits) != 1 || !strings.Contains(state.s.StageVisits[0].Output.Content, "artifact_receipt") {
						t.Fatal("ack not persisted")
					}
				}
				if tc.mismatch {
					var recovery *executor.ArtifactRecoveryError
					if !errors.As(err, &recovery) {
						t.Fatal("ack mismatch did not require recovery")
					}
				}
			})
		}
	}
}

// This bypasses admission deliberately: an already admitted run can loop back
// into an output stage. A run admitted without a settings contract (legacy mode)
// cannot execute it, and an unknown placement has no staged runner at all. The
// entry guard must win even with no finalizer, hook or workspace configured,
// before resolving an engine or preparing files.
func TestArtifactPoolStageEntryBeforeEngine(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", t.TempDir())
	def := &process.ProcessDefinition{States: map[string]process.State{"compose": {Outputs: []process.OutputArtifact{{Name: "result", Path: ".weft/artifacts/result.md"}}}}}
	for _, tc := range []struct{ placement, reason string }{{"pool", executor.ExecutionContractUnsupported}, {"", "ARTIFACT_PLACEMENT_UNSUPPORTED"}} {
		calls := 0
		w := &WorkflowRunner{engineFactory: func(string) (executor.RuntimeEngine, error) { calls++; return nil, errors.New("engine effect") }}
		_, err := w.executeWorkAttempt(context.Background(), nil, &executor.TaskLease{Run: executor.RunBinding{Placement: tc.placement}}, nil, def, "compose", "", 0)
		var refusal *executor.ExecutionPlacementError
		if !errors.As(err, &refusal) || refusal.Reason != tc.reason || refusal.State != "compose" || calls != 0 {
			t.Fatalf("placement %q stage-entry refusal=%v engine effects=%d", tc.placement, err, calls)
		}
	}
}

func TestArtifactPoolLoopBackBeforeEngine(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", t.TempDir())
	raw := `process: {name: opaque}
initial: compose
states:
 - name: compose
   executor_action: compose
   outputs: [{name: result, path: .weft/artifacts/result.md}]
   artifact_hook: {version: 1, handler: opaque}
 - {name: implement, executor_action: implement}
 - {name: done, terminal: true, terminal_kind: success}
transitions:
 - {from: compose, to: [implement, done]}
 - {from: implement, to: [compose]}
`
	returned := false
	engine := &artifactRunEngine{returned: &returned}
	factoryCalls := 0
	backend := &wfMockBackend{}
	w := NewWorkflowRunner(backend, func(string) (executor.RuntimeEngine, error) { factoryCalls++; return engine, nil }, &wfMockProvisioner{rootDir: t.TempDir()}, nil)
	lease := &executor.TaskLease{Run: executor.RunBinding{Placement: "pool"}, TaskID: "task", LeaseToken: "token", TaskSpec: json.RawMessage(`{"task":{}}`), Workflow: &executor.WorkflowSpec{ProcessYAML: raw, StartState: "implement"}}
	// No settings contract: the run is admitted legacy and its loop-back into
	// the output stage is refused at entry.
	err := w.RunWorkflow(context.Background(), lease)
	var refusal *executor.ExecutionPlacementError
	if !errors.As(err, &refusal) || refusal.Reason != executor.ExecutionContractUnsupported || refusal.State != "compose" {
		t.Fatalf("loop-back refusal: %v", err)
	}
	if engine.calls != 1 || factoryCalls != 1 {
		t.Fatalf("want only the admitted work engine: executions=%d factories=%d", engine.calls, factoryCalls)
	}
	if len(backend.completeCalls) != 0 {
		t.Fatal("completed after refused loop-back")
	}
}
