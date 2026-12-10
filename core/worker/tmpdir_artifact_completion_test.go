//go:build linux || darwin

package worker

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
)

const (
	tmpdirArtifactPath     = ".weft/artifacts/output.md"
	tmpdirArtifactContent  = "stored output\n"
	tmpdirArtifactWorkflow = `process: {name: tmpdir-artifact}
initial: compose
states:
 - name: compose
   executor_action: compose
   outputs: [{name: result, path: .weft/artifacts/output.md}]
   artifact_hook: {version: 1, handler: opaque}
 - {name: follow_up, executor_action: execute}
 - {name: delivered, terminal: true, terminal_kind: success}
transitions:
 - {from: compose, to: [follow_up]}
 - {from: follow_up, to: [delivered]}
`
)

func TestTmpdirStoredArtifactCompletes(t *testing.T) {
	for _, tc := range []struct {
		name  string
		clone bool
	}{
		{name: "empty"},
		{name: "clone", clone: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, err := runTmpdirArtifactWorkflow(t, tc.clone, &tmpdirArtifactHook{}, nil)
			f.assertCleanComplete(t, err)
		})
	}
}

func TestTmpdirModifiedStoredArtifactRetained(t *testing.T) {
	f, err := runTmpdirArtifactWorkflow(t, false, &tmpdirArtifactHook{}, func(root string) {
		writeTmpdirChange(t, root, tmpdirArtifactPath)
	})
	f.assertHeld(t, err, tmpdirArtifactPath)
}

func TestTmpdirExtraFileBesideStoredArtifactRetained(t *testing.T) {
	extra := filepath.Join(filepath.Dir(tmpdirArtifactPath), "extra.md")
	f, err := runTmpdirArtifactWorkflow(t, true, &tmpdirArtifactHook{}, func(root string) {
		writeTmpdirChange(t, root, extra)
	})
	f.assertHeld(t, err, extra)
	if content, err := os.ReadFile(filepath.Join(f.root, tmpdirArtifactPath)); err != nil || string(content) != tmpdirArtifactContent {
		t.Errorf("stored output was altered during recovery: content=%q err=%v", content, err)
	}
}

func TestTmpdirUnackedArtifactRetained(t *testing.T) {
	f, err := runTmpdirArtifactWorkflow(t, false, &tmpdirArtifactHook{failPublish: true}, nil)
	if err == nil {
		t.Error("unacknowledged publication returned success")
	}
	trace := f.reporter.trace.snapshot()
	if slices.Contains(trace, "complete") || slices.Contains(trace, "state:delivered") {
		t.Errorf("unacknowledged output advanced to success: %v", trace)
	}
	if content, err := os.ReadFile(filepath.Join(f.root, tmpdirArtifactPath)); err != nil || string(content) != tmpdirArtifactContent {
		t.Errorf("unacknowledged output was lost: content=%q err=%v", content, err)
	}
}

// Reuse the artifact hook fixture's acknowledgments and inject a failure only
// after Prepare succeeded and the engine output reached the publish hook.
type tmpdirArtifactHook struct {
	artifactHookFixture
	failPublish bool
	requests    []executor.ArtifactRequest
	storeAck    executor.ArtifactAck
}

func (h *tmpdirArtifactHook) Invoke(ctx context.Context, request executor.ArtifactRequest) (executor.ArtifactAck, error) {
	if request.Phase != "publish" {
		return h.artifactHookFixture.Invoke(ctx, request)
	}
	h.requests = append(h.requests, request)
	h.fail = h.failPublish
	ack, err := h.artifactHookFixture.Invoke(ctx, request)
	h.storeAck = ack
	return ack, err
}

func runTmpdirArtifactWorkflow(t *testing.T, clone bool, hook *tmpdirArtifactHook, afterStore func(string)) (*tmpdirCompletionFixture, error) {
	t.Helper()
	f := newTmpdirCompletionFixture(t, true, clone)
	f.lease.Workflow.ProcessYAML = tmpdirArtifactWorkflow
	f.lease.TaskSpec = json.RawMessage(`{"task":{}}`)
	f.lease.Contract.ExecutionSettingsVersion = executor.ExecutionSettingsVersion
	f.lease.Contract.ExecutorDefaults = executor.ExecutionSettingsSnapshot{"fixture": {Adapter: "fixture"}}
	state := &isolatedRunState{artifactRunState: artifactRunState{c: executor.RunStateContext{
		Run: f.lease.Run, ExecutionID: f.lease.ExecutionID, AuthorRef: "executor",
		Subject: executor.RunStateSubject{TaskRef: f.lease.TaskID}, Workflow: executor.RunStateWorkflow{SHA256: "sha"},
	}}}
	calls := 0
	engine := workerRuntimeEngineFunc(func(_ context.Context, lease executor.TaskLease, ws *executor.Workspace) (gate.StageOutput, error) {
		calls++
		f.root = ws.RootDir
		switch calls {
		case 1:
			if err := os.WriteFile(filepath.Join(ws.RootDir, tmpdirArtifactPath), []byte(tmpdirArtifactContent), 0600); err != nil {
				t.Fatal(err)
			}
			f.store.add(executor.GateCheckpoint{
				CommandID: "tmpdir-artifact-checkpoint", TaskID: lease.TaskID, ExecutionID: lease.ExecutionID,
				LeaseToken: lease.LeaseToken, LeaseGeneration: lease.LeaseGeneration, WorkspacePath: ws.RootDir,
			})
		case 2:
			if hook.storeAck.StoredRef == "" {
				t.Fatal("follow-up stage ran before the store acknowledgment")
			}
			if afterStore != nil {
				afterStore(ws.RootDir)
			}
		default:
			t.Fatalf("unexpected engine attempt %d", calls)
		}
		return gate.StageOutput{Data: "engine output"}, nil
	})
	runner := NewRunOnceExecutor(RunOnceConfig{
		Reporter: f.reporter, Provisioner: f.provisioner, Checkpoints: f.store,
		RunStates: state, Artifacts: hook, ExecutionSettingsVersion: executor.ExecutionSettingsVersion,
		EngineFactory: func(string) (executor.RuntimeEngine, error) { return engine, nil },
		WrapSink: func(base executor.EventSink) executor.EventSink {
			f.sink = &runOnceSinkSpy{base: base}
			return f.sink
		},
	})
	_, err := runner.RunOnce(t.Context(), RunInput{
		Lease: f.lease, Authority: f.reporter, RenewalCadence: 30 * time.Second, NextSequence: 1, ResultExpectation: "observational",
	})
	if len(hook.requests) != 1 || len(hook.requests[0].Files) != 1 {
		t.Fatalf("expected one publication attempt with one file, got %v: %v", hook.requests, err)
	}
	if file := hook.requests[0].Files[0]; file.Path != tmpdirArtifactPath || string(file.Content) != tmpdirArtifactContent || file.Digest == "" {
		t.Fatalf("unexpected published file: %+v", file)
	}
	if hook.failPublish {
		if calls != 1 || hook.storeAck.StoredRef != "" {
			t.Fatalf("failed publish advanced: engine calls=%d ack=%+v", calls, hook.storeAck)
		}
	} else if calls != 2 || executor.ValidateArtifactAck(hook.requests[0], hook.storeAck) != nil {
		t.Fatalf("validated store acknowledgment and follow-up stage needed: engine calls=%d ack=%+v err=%v", calls, hook.storeAck, err)
	}
	return f, err
}
