package service

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
	"wefthq.dev/weft/core/plugin/daemonproto/conformancetest"
	"wefthq.dev/weft/core/process"
	"wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

type protectedHook struct {
	store storage.Store
	calls int
}

func (*protectedHook) Contract(context.Context) error { return nil }
func (h *protectedHook) Invoke(ctx context.Context, r executor.ArtifactRequest) (executor.ArtifactAck, error) {
	var ack executor.ArtifactAck
	err := h.store.WithTx(ctx, func(tx storage.Store) error {
		var err error
		ack, err = (ArtifactHookService{Store: tx}).Invoke(ctx, r, r.Binding.Actor)
		return err
	})
	h.calls++
	return ack, err
}

func TestDraftReplacementProtectedAtPrepare(t *testing.T) {
	for _, row := range []struct {
		name, actor, remedy string
		approved            bool
	}{
		{"live", "new-agent", "release", false},
		{"approved", "new-agent", "implementation", true},
		{"approved-self", "author", "implementation", true},
	} {
		t.Run(row.name, func(t *testing.T) {
			svc, store, task, d, c := attestationFixture(t, model.TaskStatusDesignReady)
			if row.approved {
				if _, err := svc.Attest(t.Context(), c); err != nil {
					t.Fatal(err)
				}
			} else {
				if _, err := svc.tasks.TransitionTask(t.Context(), task.ID, TaskTransitionCommand{Status: model.TaskStatusClaimed, Force: true, ClaimedBy: d.Author}); err != nil {
					t.Fatal(err)
				}
			}
			before := b4ServiceGet(t, store, task.ID)
			if !row.approved && before.ClaimedBy != d.Author {
				t.Fatalf("fixture claimant %q", before.ClaimedBy)
			}
			current, err := store.GetDesign(t.Context(), d.ID)
			if err != nil {
				t.Fatal(err)
			}
			r := executor.ArtifactRequest{Version: 1, Phase: "prepare", Hook: process.ArtifactHook{Version: 1, Handler: "design.store_review"}, Binding: executor.ArtifactBinding{Actor: row.actor, TaskRef: task.ID, RunID: "new-run", Attempt: 1, Generation: "1", Stage: "needs_design", Visit: 1, WorkflowDigest: "sha"}}
			executor.SealArtifactRequest(&r)
			h := &protectedHook{store: store}
			conformancetest.RunArtifactPrepareConflict(t, h, r, `"`+d.Author+`"`, row.remedy)
			assertNoLaunch(t, h, r.Binding)
			if !row.approved {
				r.Binding.Actor, r.Binding.RunID = d.Author, "author-run"
				executor.SealArtifactRequest(&r)
				conformancetest.RunArtifactPrepareAllowed(t, &protectedHook{store: store}, r, current.ID, designArtifactRevision(current))
			}
			after, err := store.GetDesign(t.Context(), d.ID)
			if err != nil || h.calls != 2 || !reflect.DeepEqual(current, after) || !reflect.DeepEqual(before, b4ServiceGet(t, store, task.ID)) {
				t.Fatal("prepare changed protected state", err)
			}
		})
	}
}

// Run through worker execution, counting actual Execute calls independently
// of the direct conformance assertion on the provider's error.
type prepareProbe struct {
	worker.TaskLeaser
	executor.TaskSource
	executor.RunStateStore
	spec    []byte
	root    string
	calls   int
	state   executor.RunState
	binding executor.RunStateContext
}

func (p *prepareProbe) Execute(_ context.Context, lease executor.TaskLease, _ *executor.Workspace) (gate.StageOutput, error) {
	p.calls++
	p.spec = lease.TaskSpec
	return gate.StageOutput{Data: "done"}, nil
}
func (p *prepareProbe) Provision(context.Context, executor.ProvisionOpts) (*executor.Workspace, error) {
	return &executor.Workspace{RootDir: p.root, ID: "ws"}, nil
}
func (*prepareProbe) Cleanup(context.Context, *executor.Workspace) error { return nil }
func (*prepareProbe) RenewLease(_ context.Context, ref executor.LeaseRef) (worker.LeaseRenewal, error) {
	now := time.Now().UTC()
	return worker.LeaseRenewal{Lease: ref, ServerTime: now, ExpiresAt: now.Add(time.Minute)}, nil
}
func (*prepareProbe) Complete(context.Context, string, executor.RunResult) error { return nil }
func (*prepareProbe) AckTask(context.Context, string) error                      { return nil }
func (*prepareProbe) Progress(context.Context, string, int, string) error        { return nil }
func (*prepareProbe) Fail(context.Context, string, string) error                 { return nil }
func (p *prepareProbe) ExecutionContext(context.Context) (executor.RunStateContext, error) {
	return p.binding, nil
}
func (p *prepareProbe) Load(context.Context, string) (executor.RunState, error) {
	if p.state.Revision == 0 {
		return p.state, executor.ErrRunStateNotFound
	}
	return p.state, nil
}
func (p *prepareProbe) Apply(_ context.Context, _ uint64, m executor.RunStateMutation) (executor.RunStateReceipt, error) {
	p.state.Revision++
	if m.Kind == "begin_visit" {
		p.state.StageVisits = []executor.RunStateVisit{{Number: 1, Stage: m.Stage, ActorRef: m.ActorRef, Status: "in_flight"}}
	}
	return executor.RunStateReceipt{RunID: p.binding.Run.RunID, Revision: p.state.Revision, Digest: executor.RunStateMutationDigest(p.state.Revision-1, m)}, nil
}

func assertNoLaunch(t *testing.T, h executor.ArtifactHooks, b executor.ArtifactBinding) {
	t.Helper()
	calls, err := RunPrepareProbe(t, h, b)
	var conflict *executor.ArtifactError
	if calls != 0 || !errors.As(err, &conflict) || conflict.Reason != "ARTIFACT_REVISION_CONFLICT" {
		t.Fatalf("launches=%d err=%v", calls, err)
	}
}

func RunPrepareProbe(t *testing.T, h executor.ArtifactHooks, b executor.ArtifactBinding) (int, error) {
	t.Helper()
	calls, _, err := RunStageProbe(t, h, b, nil)
	return calls, err
}

func RunStageProbe(t *testing.T, h executor.ArtifactHooks, b executor.ArtifactBinding, spec []byte) (int, []byte, error) {
	t.Helper()
	raw := `process: {name: fixture}
initial: needs_design
states:
 - name: needs_design
   executor_action: design
   outputs: [{name: output, path: .weft/artifacts/output.md}]
   artifact_hook: {version: 1, handler: design.store_review}
 - {name: in_progress, executor_action: implement}
 - {name: done, terminal: true, terminal_kind: success}
transitions:
 - {from: needs_design, to: [done, in_progress]}
 - {from: in_progress, to: [done]}
`
	run := executor.RunBinding{RunID: b.RunID, Attempt: 1, Placement: "adhoc", DispatchedAt: time.Now().UTC(), Lease: executor.LeaseRef{Token: "token", Generation: b.Generation}}
	lease := executor.TaskLease{Run: run, TaskID: b.TaskRef, ExecutionID: "execution", TaskSpec: []byte(`{"task":{"title":"fixture"}}`), LeaseToken: "token", LeaseGeneration: b.Generation, LeaseTimeout: time.Minute, RequiredEngine: "fixture", Workflow: &executor.WorkflowSpec{ProcessYAML: raw}, Contract: executor.TaskContract{ExecutionSettingsVersion: 1, ExecutorDefaults: executor.ExecutionSettingsSnapshot{"fixture": {Adapter: "fixture"}}}}
	if spec != nil {
		lease.TaskSpec = spec
		lease.Workflow.StartState = "in_progress"
	}
	p := &prepareProbe{root: t.TempDir(), binding: executor.RunStateContext{Run: run, AuthorRef: b.Actor, ExecutionID: lease.ExecutionID, Subject: executor.RunStateSubject{TaskRef: b.TaskRef}, Workflow: executor.RunStateWorkflow{SHA256: b.WorkflowDigest}}}
	runner := worker.NewRunOnceExecutor(worker.RunOnceConfig{Reporter: p, Provisioner: p, RunStates: p, Artifacts: h, ExecutionSettingsVersion: 1, EngineFactory: func(string) (executor.RuntimeEngine, error) { return p, nil }})
	_, err := runner.RunOnce(t.Context(), worker.RunInput{Lease: lease, Authority: p, RenewalCadence: time.Second, NextSequence: 1, HostAdhoc: true, ResultExpectation: "observational"})
	return p.calls, p.spec, err
}
func (*prepareProbe) EnterWorkflowState(context.Context, string, string, string) error { return nil }
