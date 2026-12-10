//go:build darwin || linux

package unifieddispatch

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/daemonproto/conformancetest"
	"wefthq.dev/weft/core/process"
	"wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/internal/daemon/adhoclease"
	"wefthq.dev/weft/internal/daemon/dispatch/admissionstore"
	"wefthq.dev/weft/internal/daemon/runcomposition"
	"wefthq.dev/weft/internal/daemon/runstate"
	"wefthq.dev/weft/internal/daemon/taskcoord"
	"wefthq.dev/weft/internal/worker/runtimepath"
	"wefthq.dev/weft/plugins/weft-local/pluginserver"
	"wefthq.dev/weft/test/e2e/internal/e2eutil"
)

type recordingAdhocReporter struct {
	*taskcoord.Reporter
	record *recording
}

func (r *recordingAdhocReporter) Complete(ctx context.Context, token string, result executor.RunResult) error {
	r.record.beforeEffect(ctx)
	r.record.terminal(token, "complete")
	return r.Reporter.Complete(ctx, token, result)
}
func (r *recordingAdhocReporter) Fail(ctx context.Context, token, reason string) error {
	r.record.terminal(token, "fail")
	return r.Reporter.Fail(ctx, token, reason)
}
func (r *recordingAdhocReporter) Escalate(ctx context.Context, token string, event executor.EscalationEvent) error {
	r.record.terminal(token, "escalate")
	return r.Reporter.Escalate(ctx, token, event)
}

func composedAdhoc(t *testing.T, binaries tools) {
	f := newFixture(t, binaries, "30s")
	for _, entry := range f.pub.ChildEnv {
		key, value, ok := strings.Cut(entry, "=")
		if ok {
			t.Setenv(key, value)
		}
	}
	native := e2eutil.NewNativeProvider(t, f.pub.Env.Root, filepath.Join(f.pub.Env.Root, "bin", "codex"), unifiedEngineEnv)
	task := f.task("composed ad hoc")
	journal := admissionstore.New(filepath.Join(f.pub.Env.Root, ".weft", "daemon.db"))
	candidate := admissionstore.Candidate{Scope: f.pub.Env.Root, Kind: "enqueue", Key: uuid.NewString(), Digest: "unified-composed", Placement: "adhoc", FrozenRequest: []byte(`{"placement":"adhoc"}`)}
	admitted, _, err := journal.Resolve(t.Context(), candidate, uuid.NewString)
	if err != nil {
		t.Fatal(err)
	}
	admission, err := journal.Stamp(t.Context(), admitted, time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	layout, err := runtimepath.Current()
	if err != nil {
		t.Fatal(err)
	}
	authority, err := journal.OpenAdhocAuthority(t.Context(), layout, runtimepath.Capture())
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := authority.Close(); err != nil {
			t.Error(err)
		}
	}()
	grant, err := authority.Acquire(t.Context(), adhoclease.GrantRequest{Admission: admission, SourceRoot: f.pub.Env.Root, TaskRef: task, TTL: time.Minute, Cadence: time.Second})
	if err != nil {
		t.Fatal(err)
	}
	bootstrap, err := authority.ReferenceBootstrap(t.Context(), "weft-local")
	if err != nil {
		t.Fatal(err)
	}
	launcher := conformancetest.NewAdhocLauncher(t, "weft-local")
	launchJSON, err := json.Marshal(launcher.Bootstrap)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv(daemonproto.AdhocReferenceBootstrapEnv, string(launchJSON))
	pluginserver.RegisterTaskAdhocHandlers(native.Registry, native.Plugin)
	launcher.Attach(t, native.Call, bootstrap)
	raw, err := native.Call(t.Context(), daemonproto.MethodTaskAdhocContract, json.RawMessage(`{"version":2}`))
	if err != nil {
		t.Fatal(err)
	}
	contract, err := daemonproto.DecodeAdhocContractResult(raw)
	if err != nil {
		t.Fatal(err)
	}
	binding, err := authority.RequestTaskBinding(t.Context(), grant, "weft-local", contract.StoreID, grant.OwnerID)
	if err != nil {
		t.Fatal(err)
	}
	adapter := &taskcoord.Adapter{Authority: authority, Grant: grant, Binding: binding, Bootstrap: bootstrap, Call: native.Call}
	reserve, err := adapter.Request("reserve", daemonproto.TaskAdhocCommand{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = adapter.Execute(t.Context(), reserve); err != nil {
		t.Fatal(err)
	}
	if err = adapter.Activate(t.Context()); err != nil {
		t.Fatal(err)
	}
	defer func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := authority.RequestRevocation(ctx, grant); err != nil {
			t.Error(err)
		}
		if err := adapter.ResolveOutstanding(ctx); err != nil {
			t.Error(err)
		}
		if err := adapter.UnlockTask(ctx, task, binding.ActorID); err != nil {
			t.Error(err)
		}
		if err := authority.Fence(ctx, grant); err != nil {
			t.Error(err)
		}
		release, err := adapter.Request("release", struct{}{})
		if err == nil {
			_, err = adapter.Execute(ctx, release)
		}
		if err != nil {
			t.Error(err)
		}
	}()
	def, err := process.ParseProcessYAML([]byte(workflow()))
	if err != nil {
		t.Fatal(err)
	}
	sm := process.NewStateMachine(def)
	local := authority.NewReporter(grant, func(from, to string) bool {
		if from == "" {
			return to == "working"
		}
		return sm.IsLegalTransition(from, to)
	})
	physical, err := taskcoord.NewReporter(adapter, local)
	if err != nil {
		t.Fatal(err)
	}
	record := newRecording()
	reporter := &recordingAdhocReporter{Reporter: physical, record: record}
	assertReporterCapabilities(t, physical, reporter)
	managed, err := executor.NewManagedWorktreeProvisioner(executor.ManagedWorktreeConfig{SourceRoot: f.pub.Env.Root, BaseDir: layout.Workspaces()})
	if err != nil {
		t.Fatal(err)
	}
	provisioner := authority.GuardWorkspace(grant, managed.(executor.LeaseWorkspaceProvisioner))
	sum := sha256.Sum256([]byte(workflow()))
	writer, err := runstate.NewAdhocWriter(t.Context(), runstate.New(filepath.Join(f.pub.Env.Root, ".weft", "daemon.db")), authority, grant, &binding, executor.RunStateWorkflow{Name: def.Name, Version: def.Version, SHA256: hex.EncodeToString(sum[:])}, nil)
	if err != nil {
		t.Fatal(err)
	}
	quest, err := native.Deps.Hydration.Hydrator.Hydrate(t.Context(), map[string]any{"task_id": task})
	if err != nil {
		t.Fatal(err)
	}
	spec, err := json.Marshal(quest)
	if err != nil {
		t.Fatal(err)
	}
	factory := runcomposition.EngineFactoryFromRegistry(native.Engines)
	wf := native.Capabilities.Workflow(reporter, factory, provisioner)
	config := worker.RunOnceConfig{Reporter: reporter, Provisioner: provisioner, EngineFactory: factory, Gates: native.Capabilities.Gates, PromptContextExtractor: native.Capabilities.Prompts, Workflow: wf, WrapSink: record.wrap, ExecutionSettingsVersion: executor.ExecutionSettingsVersion, RunStates: writer, Locker: adapter, LockerID: binding.ActorID, Artifacts: taskcoord.ArtifactHooks{Adapter: adapter, Declared: native.Capabilities.ArtifactDeclaration}}
	lease := executor.TaskLease{Run: grant.Run, LeaseToken: grant.Run.Lease.Token, LeaseGeneration: grant.Run.Lease.Generation, ExecutionID: grant.OwnerID, TaskID: task, TaskSpec: spec, RequiredEngine: "codex", LeaseTimeout: time.Minute, Workflow: &executor.WorkflowSpec{ProcessName: def.Name, ProcessYAML: workflow(), StartState: "working"}, Contract: executor.TaskContract{ExecutionSettingsVersion: executor.ExecutionSettingsVersion, ExecutorDefaults: native.Engines.ExecutionDefaults(), ExecutionTimeout: 30 * time.Second, RevisionBudget: 10, WorkspaceMode: "worktree", Model: "fixture-model"}}
	done := make(chan error, 1)
	runCtx, stopRun := context.WithCancel(t.Context())
	defer stopRun()
	go func() {
		_, err := worker.NewRunOnceExecutor(config).RunOnce(authority.ProcessContext(runCtx, grant), worker.RunInput{Lease: lease, Authority: authority.Authority(grant), RenewalCadence: time.Second, NextSequence: 1})
		done <- err
	}()
	t.Cleanup(func() {
		stopRun()
		select {
		case <-done:
		case <-time.After(10 * time.Second):
			t.Error("composed ad hoc cleanup did not join")
		}
	})
	f.driveRecorded(record, 1)
	select {
	case err := <-done:
		done <- err
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(e2eutil.WorkerTerminalTimeout):
		t.Fatal("composed ad hoc did not return")
	}
	record.seal(t)
	record.assert(t, 1)
	f.assertGates(task)
}
