package pluginserver

import (
	"context"
	"database/sql"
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
	"wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/internal/daemon/runstate"
	"wefthq.dev/weft/internal/daemon/taskcoord"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	sdlccontract "wefthq.dev/weft/sdlc-contract"
)

// Legacy deleting provisioners must respect the same hold as managed ones.
// This root is supplied exclusively by t.TempDir, never the source checkout.
type failedArtifactDeletingProvider struct {
	root    string
	cleaned int
}

func (p *failedArtifactDeletingProvider) Provision(context.Context, executor.ProvisionOpts) (*executor.Workspace, error) {
	return &executor.Workspace{ID: "failed-artifact-workspace", RootDir: p.root}, nil
}

func (p *failedArtifactDeletingProvider) Cleanup(context.Context, *executor.Workspace) error {
	p.cleaned++
	return os.RemoveAll(p.root)
}

type failedArtifactCountingHooks struct {
	executor.ArtifactHooks
	prepared, published int
}

func (h *failedArtifactCountingHooks) Invoke(ctx context.Context, r executor.ArtifactRequest) (executor.ArtifactAck, error) {
	if r.Phase == "prepare" {
		h.prepared++
	}
	if r.Phase == "publish" {
		h.published++
	}
	return h.ArtifactHooks.Invoke(ctx, r)
}

type failedArtifactWriter struct {
	outputs []process.OutputArtifact
	calls   int
}

func (e *failedArtifactWriter) Execute(_ context.Context, _ executor.TaskLease, ws *executor.Workspace) (gate.StageOutput, error) {
	e.calls++
	for _, out := range e.outputs {
		if err := os.WriteFile(filepath.Join(ws.RootDir, out.Path), []byte("completed draft "+out.Name+"\n"), 0600); err != nil {
			return gate.StageOutput{}, err
		}
	}
	return gate.StageOutput{}, errors.New("engine exited with code -1 after writing declared outputs")
}

func TestFailedArtifactStageDoesNotStoreDesignOrAdvance(t *testing.T) {
	t.Parallel()
	if !executor.ArtifactPlatformSupported {
		t.Skip("artifact collector platform unsupported")
	}

	f := newCoordFixture(t)
	ctx := t.Context()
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
	before, err := f.store.GetTask(ctx, f.task)
	if err != nil {
		t.Fatal(err)
	}
	def, err := process.ParseProcessYAML(raw)
	if err != nil {
		t.Fatal(err)
	}
	g, b := f.adapter.Grant, f.adapter.Binding
	writer, err := runstate.NewAdhocWriter(ctx, runstate.New(filepath.Join(f.root, ".weft", "daemon.db")), f.host, g, &b, executor.RunStateWorkflow{Name: def.Name, Version: def.Version, SHA256: executor.ArtifactDigest(string(raw))}, nil)
	if err != nil {
		t.Fatal(err)
	}
	hooks := &failedArtifactCountingHooks{ArtifactHooks: taskcoord.ArtifactHooks{Adapter: f.adapter, Declared: func(context.Context) error { return nil }}}
	engine := &failedArtifactWriter{outputs: def.States["needs_design"].Outputs}
	if len(engine.outputs) != 6 {
		t.Fatalf("fixture requires all six stock declared outputs, got %d", len(engine.outputs))
	}
	provider := &failedArtifactDeletingProvider{root: t.TempDir()}
	runner := worker.NewRunOnceExecutor(worker.RunOnceConfig{
		ExecutionSettingsVersion: executor.ExecutionSettingsVersion, RunStates: writer, Artifacts: hooks,
		Reporter: f.host.NewReporter(g, func(string, string) bool { return true }), Provisioner: provider,
		EngineFactory: func(string) (executor.RuntimeEngine, error) { return engine, nil },
	})
	lease := executor.TaskLease{LeaseTimeout: g.TTL, Run: g.Run, LeaseToken: g.Run.Lease.Token, LeaseGeneration: g.Run.Lease.Generation, ExecutionID: g.OwnerID, TaskID: f.task, RequiredEngine: "fixture", TaskSpec: json.RawMessage(`{"task":{"title":"failed artifact fixture"}}`), Workflow: &executor.WorkflowSpec{ProcessYAML: string(raw), StartState: "needs_design", TargetState: "design_ready"}, Contract: executor.TaskContract{ExecutionSettingsVersion: executor.ExecutionSettingsVersion, ExecutorDefaults: executor.ExecutionSettingsSnapshot{"fixture": {Adapter: "codex", Model: "fixture-model"}}}}
	observation, err := runner.RunOnce(ctx, worker.RunInput{Lease: lease, Authority: f.host.Authority(g), RenewalCadence: time.Second, NextSequence: 1, ResultExpectation: "observational"})
	var handled *executor.HandledRunError
	if !errors.As(err, &handled) || engine.calls != 1 || !observation.Terminal.Confirmed || observation.Terminal.Kind != executor.TerminalReportFail {
		t.Fatalf("fixture missed confirmed post-engine Fail: calls=%d observation=%+v err=%v", engine.calls, observation, err)
	}
	if hooks.prepared != 1 || hooks.published != 0 {
		t.Errorf("failed engine crossed publication boundary: prepare=%d publish=%d", hooks.prepared, hooks.published)
	}
	if saved, err := f.store.GetDesignByTaskID(ctx, f.task); !errors.Is(err, model.ErrNotFound) || saved != nil {
		t.Errorf("failed engine stored a design: saved=%+v err=%v", saved, err)
	}
	reviews, err := f.store.ListReviewResults(ctx, storage.ReviewResultFilter{TaskID: f.task})
	if err != nil || len(reviews) != 0 {
		t.Errorf("failed engine was reviewed: reviews=%+v err=%v", reviews, err)
	}
	after, err := f.store.GetTask(ctx, f.task)
	if err != nil {
		t.Fatal(err)
	}
	if after.Status != before.Status {
		t.Errorf("failed output advanced plugin lifecycle: before=%s after=%s", before.Status, after.Status)
	}
	state, err := writer.Load(ctx, g.Run.RunID)
	if err != nil || len(state.StageVisits) != 1 || state.StageVisits[0].Status != "aborted" || state.StageVisits[0].Output.Content != "" {
		t.Errorf("failed visit became successful output: state=%+v err=%v", state, err)
	}
	// A new read-only connection proves this locator is in the acknowledged
	// physical failure record, not just the returned in-memory observation.
	db, err := sql.Open("sqlite", "file:"+filepath.Join(f.root, ".weft", "daemon.db")+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	var persisted []byte
	if err := db.QueryRowContext(ctx, `SELECT payload FROM adhoc_operations WHERE run_id=? AND kind='fail' AND state='confirmed'`, g.Run.RunID).Scan(&persisted); err != nil {
		t.Fatal(err)
	}
	var operation struct {
		Value struct {
			Reason string `json:"reason"`
		} `json:"value"`
	}
	if err := json.Unmarshal(persisted, &operation); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(operation.Value.Reason, "\nWEFT_ARTIFACT_RECOVERY_V1:") || !strings.HasSuffix(operation.Value.Reason, "\n") {
		t.Errorf("durable Fail omitted framed recovery locator: %s", persisted)
	}
	for _, out := range engine.outputs {
		if !strings.Contains(operation.Value.Reason, out.Path) {
			t.Errorf("durable Fail omitted output %s", out.Path)
		}
	}
	for _, out := range engine.outputs {
		got, err := os.ReadFile(filepath.Join(provider.root, out.Path))
		if err != nil || string(got) != "completed draft "+out.Name+"\n" {
			t.Errorf("failed stage destroyed draft %s: got=%q err=%v", out.Name, got, err)
		}
	}
	if provider.cleaned != 0 {
		t.Errorf("failed artifact legacy provisioner cleaned %d times", provider.cleaned)
	}
	var terminal []byte
	for _, receipt := range observation.Events {
		if receipt.Event != nil && receipt.Event.Kind == "terminal_outcome" {
			terminal = receipt.Event.Payload
		}
	}
	var event struct {
		Recovery json.RawMessage `json:"artifact_recovery"`
	}
	if err := json.Unmarshal(terminal, &event); err != nil || len(event.Recovery) == 0 {
		t.Errorf("terminal report omitted artifact_recovery: payload=%s err=%v", terminal, err)
	}
	for _, out := range engine.outputs {
		if !strings.Contains(string(event.Recovery), out.Path) {
			t.Errorf("terminal recovery report omitted declared path %s", out.Path)
		}
	}
}
