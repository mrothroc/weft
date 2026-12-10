package pluginserver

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
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/process"
	"wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/internal/daemon/runstate"
	"wefthq.dev/weft/internal/daemon/taskcoord"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	shareddesigns "wefthq.dev/weft/plugins/weft-local/sharedhandlers/designs"
	sdlccontract "wefthq.dev/weft/sdlc-contract"
)

func TestArtifactHookFencedWireAndUncertainReceipt(t *testing.T) {
	t.Parallel()
	for _, drop := range []bool{false, true} {
		t.Run(map[bool]string{false: "acknowledged", true: "lost-reply"}[drop], func(t *testing.T) {
			f := newCoordFixture(t)
			ctx := t.Context()
			hooks, r := prepareAdhocDesignPublication(t, f)
			var sent daemonproto.AdhocEffectParams
			original := f.adapter.Call
			publishes := 0
			f.adapter.Call = func(ctx context.Context, method string, raw json.RawMessage) (json.RawMessage, error) {
				if method == daemonproto.MethodTaskAdhocApply {
					var p daemonproto.AdhocEffectParams
					if err := json.Unmarshal(raw, &p); err != nil {
						return nil, err
					}
					if p.Operation.Kind == "artifact" {
						sent = p
						publishes++
					}
				}
				response, err := original(ctx, method, raw)
				if drop && method == daemonproto.MethodTaskAdhocApply && err == nil {
					return nil, errors.New("reply lost after commit")
				}
				return response, err
			}
			ack, err := hooks.Invoke(ctx, r)
			if drop {
				var recovery *executor.ArtifactRecoveryError
				if !errors.As(err, &recovery) {
					t.Fatalf("lost response allowed fallback: %v", err)
				}
				receipt, e := f.adapter.Inspect(ctx, sent)
				if e != nil || receipt.Artifact == nil {
					t.Fatalf("exact receipt missing: %+v %v", receipt, e)
				}
				ack = *receipt.Artifact
			} else if err != nil {
				t.Fatal(err)
			}
			if publishes != 1 {
				t.Fatalf("resent publication %d times", publishes)
			}
			if err := executor.ValidateArtifactAck(r, ack); err != nil {
				t.Fatal(err)
			}
			saved, err := f.store.GetDesignByTaskID(ctx, f.task)
			if err != nil {
				t.Fatal(err)
			}
			if saved.Author != f.adapter.Binding.ActorID || saved.Author == "coordinator" || ack.Revision == "" || ack.Receipt == "" || !ack.LifecycleSatisfied {
				t.Fatalf("unbound publication: %+v %+v", saved, ack)
			}
			task, err := f.store.GetTask(ctx, f.task)
			if err != nil || task.ClaimedBy != saved.Author || task.LockedBy != saved.Author || string(task.Status) != "design_ready" {
				t.Fatalf("claim/lifecycle changed: %+v %v", task, err)
			}
		})
	}
}

type artifactStageProvider struct{ root string }

func (p artifactStageProvider) Provision(context.Context, executor.ProvisionOpts) (*executor.Workspace, error) {
	return &executor.Workspace{ID: "artifact-fixture", RootDir: p.root}, nil
}
func (artifactStageProvider) Cleanup(context.Context, *executor.Workspace) error { return nil }

type artifactStageEngine struct {
	state process.State
	calls *int
}

func (e artifactStageEngine) Execute(_ context.Context, lease executor.TaskLease, ws *executor.Workspace) (gate.StageOutput, error) {
	*e.calls++
	if !strings.Contains(string(lease.TaskSpec), ".weft/artifacts/") {
		return gate.StageOutput{}, errors.New("declared emission paths absent from engine prompt")
	}
	for _, out := range e.state.Outputs {
		if err := os.WriteFile(filepath.Join(ws.RootDir, out.Path), []byte(strings.Repeat("Requirements and security boundaries are verified by positive, negative and mutation controls. ", 40)), 0600); err != nil {
			return gate.StageOutput{}, err
		}
	}
	return gate.StageOutput{Data: "engine exited"}, nil
}
func TestArtifactDesignStageRunnerStoresAndReviews(t *testing.T) {
	t.Parallel()
	f := newCoordFixture(t)
	ctx := context.Background()
	raw := sdlccontract.MustRead("software-engineering")
	if err := os.Remove(filepath.Join(f.root, ".weft", "process.yaml")); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(f.root, ".weft", "workflows"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.root, ".weft", "workflows", "default.yaml"), raw, 0600); err != nil {
		t.Fatal(err)
	}
	f.reserve(t)
	if err := f.adapter.Activate(ctx); err != nil {
		t.Fatal(err)
	}
	def, err := process.ParseProcessYAML(raw)
	if err != nil {
		t.Fatal(err)
	}
	g := f.adapter.Grant
	b := f.adapter.Binding
	writer, err := runstate.NewAdhocWriter(ctx, runstate.New(filepath.Join(f.root, ".weft", "daemon.db")), f.host, g, &b, executor.RunStateWorkflow{Name: def.Name, Version: def.Version, SHA256: executor.ArtifactDigest(string(raw))}, nil)
	if err != nil {
		t.Fatal(err)
	}
	calls := 0
	factory := func(string) (executor.RuntimeEngine, error) {
		return executor.NewExecutorEngine(func(ctx context.Context, lease executor.TaskLease, root string) (<-chan executor.AdapterEvent, error) {
			_, err := (artifactStageEngine{state: def.States["needs_design"], calls: &calls}).Execute(ctx, lease, &executor.Workspace{RootDir: root})
			if err != nil {
				return nil, err
			}
			session := lease.StageExecution.Session
			events := make(chan executor.AdapterEvent, 2)
			events <- executor.AdapterEvent{Type: "native_session", Session: &executor.AffinitySession{Engine: lease.RequiredEngine, SessionID: "author-session", Principal: session.Principal, PortabilityScope: session.PortabilityScope}}
			events <- executor.AdapterEvent{Type: "complete"}
			close(events)
			return events, nil
		}), nil
	}
	reporter := f.host.NewReporter(g, func(string, string) bool { return true })
	runner := worker.NewRunOnceExecutor(worker.RunOnceConfig{ExecutionSettingsVersion: 1, RunStates: writer, Artifacts: taskcoord.ArtifactHooks{Adapter: f.adapter, Declared: func(context.Context) error { return nil }}, Reporter: reporter, Provisioner: artifactStageProvider{root: t.TempDir()}, EngineFactory: factory})
	lease := executor.TaskLease{LeaseTimeout: g.TTL, Run: g.Run, LeaseToken: g.Run.Lease.Token, LeaseGeneration: g.Run.Lease.Generation, ExecutionID: g.OwnerID, TaskID: f.task, RequiredEngine: "fixture", TaskSpec: json.RawMessage(`{"task":{"title":"fixture"}}`), Workflow: &executor.WorkflowSpec{ProcessYAML: string(raw), StartState: "needs_design", TargetState: "design_ready"}, Contract: executor.TaskContract{ExecutionSettingsVersion: 1, ExecutorDefaults: executor.ExecutionSettingsSnapshot{"fixture": {Adapter: "codex", Model: "fixture-model"}}}}
	_, err = runner.RunOnce(ctx, worker.RunInput{Lease: lease, Authority: f.host.Authority(g), RenewalCadence: time.Second, NextSequence: 1, ResultExpectation: "observational"})
	var handled *executor.HandledRunError
	if err != nil && !errors.As(err, &handled) {
		t.Fatal(err)
	}
	saved, err := f.store.GetDesignByTaskID(ctx, f.task)
	if err != nil {
		t.Fatal(err)
	}
	if calls != 1 || saved.Author != b.ActorID || saved.Author == g.OwnerID {
		t.Fatalf("executing binding was not the author: calls=%d design=%+v grant=%s", calls, saved, g.OwnerID)
	}
	reviews, err := f.store.ListReviewResults(ctx, storage.ReviewResultFilter{TaskID: f.task})
	if err != nil || len(reviews) == 0 {
		t.Fatalf("runner did not record review: %v", err)
	}
	state, err := writer.Load(ctx, g.Run.RunID)
	if err != nil || len(state.StageVisits) != 1 || state.StageVisits[0].Status != "complete" || !strings.Contains(state.StageVisits[0].Output.Content, "artifact_receipt") {
		t.Fatalf("completed visit acknowledgment absent: %+v %v", state, err)
	}
}

func prepareAdhocDesignPublication(t *testing.T, f *coordFixture) (taskcoord.ArtifactHooks, executor.ArtifactRequest) {
	t.Helper()
	ctx := t.Context()
	if err := os.Remove(filepath.Join(f.root, ".weft", "process.yaml")); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(f.root, ".weft", "workflows"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.root, ".weft", "workflows", "default.yaml"), sdlccontract.MustRead("software-engineering"), 0600); err != nil {
		t.Fatal(err)
	}
	f.reserve(t)
	if err := f.adapter.Activate(ctx); err != nil {
		t.Fatal(err)
	}
	hooks := taskcoord.ArtifactHooks{Adapter: f.adapter, Declared: func(context.Context) error { return nil }}
	if err := hooks.Contract(ctx); err != nil {
		t.Fatal(err)
	}
	g := f.adapter.Grant
	r := executor.ArtifactRequest{Version: 1, Phase: "prepare", Hook: process.ArtifactHook{Version: 1, Handler: "design.store_review"}, Binding: executor.ArtifactBinding{Actor: f.adapter.Binding.ActorID, TaskRef: f.task, RunID: g.Run.RunID, Attempt: g.Run.Attempt, Generation: g.Run.Lease.Generation, WorkflowDigest: executor.ArtifactDigest("fixture-workflow"), Stage: "needs_design", Visit: 1}}
	executor.SealArtifactRequest(&r)
	prepare, err := hooks.Invoke(ctx, r)
	if err != nil {
		t.Fatal(err)
	}
	r.Phase = "publish"
	r.ExpectedRevision = prepare.Revision
	for _, name := range shareddesigns.RequiredSections() {
		content := strings.Repeat("Detailed requirements, security analysis, tests and objective verification. ", 30)
		if name == "proposed_solution" {
			content += "<alternatives_considered>Reuse the existing transaction rather than create another authority.</alternatives_considered>"
		}
		if name == "implementation_plan" {
			content += "<phases>Phase 1: red tests. Phase 2: implement. Phase 3: verify mutations.</phases>"
		}
		r.Files = append(r.Files, executor.ArtifactFile{Name: name, Path: ".weft/artifacts/" + name + ".md", Content: []byte(content)})
	}
	executor.SealArtifactRequest(&r)

	return hooks, r
}
