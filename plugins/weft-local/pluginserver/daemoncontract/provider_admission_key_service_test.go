package daemoncontract_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/core/executor"
	public "wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/worker"
	host "wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/internal/daemon/dispatch"
	"wefthq.dev/weft/internal/daemon/dispatch/admissionstore"
	"wefthq.dev/weft/internal/daemon/escalation"
	hostexecutor "wefthq.dev/weft/internal/executor"
	"wefthq.dev/weft/internal/mcp"
	"wefthq.dev/weft/internal/process"
	"wefthq.dev/weft/internal/testutil/processfixture"
	fixtureresolver "wefthq.dev/weft/internal/testutil/processfixture/resolver"
	weftlocal "wefthq.dev/weft/plugins/weft-local"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/pluginserver"
	"wefthq.dev/weft/plugins/weft-local/runtimeexecutor"
)

func TestProviderAdmissionKeyServicePair(t *testing.T) {
	t.Parallel()
	h := startDaemonStdioSession(t, func(r *pluginserver.Registry, p *weftlocal.Plugin) ([]string, error) {
		pluginserver.RegisterDaemonWorkerHandlers(r, p)
		return pluginserver.RegisterDaemonDispatchMCPHandlers(r, p)
	})
	project, err := h.projSvc.Create(t.Context(), model.CreateProject{Name: "binding project"})
	if err != nil {
		t.Fatal(err)
	}
	task, err := h.taskSvc.Create(t.Context(), model.CreateTask{ProjectID: project.ID, Title: "binding task"})
	if err != nil {
		t.Fatal(err)
	}
	registry := hostexecutor.NewExecutorRegistry()
	registry.RegisterAdapter("fixture", func(hostexecutor.ExecutorConfig) (hostexecutor.Executor, error) { return nil, nil })
	if err = registry.LoadFromConfig([]hostexecutor.ExecutorConfig{{Name: "engine", Adapter: "fixture"}}); err != nil {
		t.Fatal(err)
	}
	var sent []byte
	var sentDigest string
	dropStage := 0
	var retainedReceipt []byte
	invoke := func(_ context.Context, method string, raw json.RawMessage) (json.RawMessage, error) {
		if method == host.MethodEnqueue {
			p, err := host.DecodeEnqueueParams(raw)
			if err != nil {
				return nil, err
			}
			if sent == nil {
				sent = append([]byte(nil), p.Request...)
				sentDigest = p.RequestDigest
			} else if string(sent) != string(p.Request) || sentDigest != p.RequestDigest {
				t.Fatal("replay rebuilt frozen submission bytes/digest")
			}
		}
		if method == host.MethodEnqueue && dropStage == 0 {
			dropStage++
			return nil, io.ErrUnexpectedEOF
		}
		response := h.Call(method, raw)
		if method == host.MethodEnqueue && response.Error == nil && dropStage == 1 {
			dropStage++
			if err := h.store.DB().QueryRow(`SELECT receipt FROM dispatch_lifecycle_receipts WHERE effect_kind='acceptance'`).Scan(&retainedReceipt); err != nil {
				t.Fatal(err)
			}
			return nil, io.ErrUnexpectedEOF
		}
		return host.DecodeDaemonResponse(method, &response)
	}
	queue := mcp.NewProtocolEnqueuer(invoke, func() []string { return []string{"engine"} })
	journalPath := filepath.Join(h.root, "daemon.db")
	deps := dispatch.Deps{ProcessResolver: fixtureresolver.New(t), ProjectRoot: h.root, Registry: registry, Enqueuer: queue, AdmissionJournal: admissionstore.New(journalPath)}
	input := dispatch.EnqueueInput{TaskID: task.ID, Workflow: "simple-pipeline", Prompt: "binding payload", Executor: "engine", AdmissionKey: "scheduler:v1:producer-fixture"}
	for attempt := range 4 {
		svc := dispatch.NewService(deps)
		prepared, err := svc.PrepareEnqueue(t.Context(), input, dispatch.ConfigSnapshot{})
		if err != nil {
			t.Fatal(err)
		}
		_, err = prepared.Submit(t.Context())
		prepared.FinalizeSession(t.Context())
		if (attempt < 2) != (err != nil) {
			t.Fatalf("retained submission attempt %d: %v", attempt, err)
		}
		deps.AdmissionJournal = admissionstore.New(journalPath) // Host journal restart.
	}
	var frozen struct {
		Run executor.RunAdmission `json:"run_admission"`
		Key string                `json:"admission_key"`
	}
	if err = json.Unmarshal(sent, &frozen); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(frozen.Key, "admission:v2:") || frozen.Key == input.AdmissionKey {
		t.Fatal("producer key substituted for provider key")
	}
	db, err := sql.Open("sqlite", journalPath)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	var key, run string
	if err = db.QueryRow(`SELECT provider_admission_key,run_id FROM dispatch_admissions WHERE operation_key=?`, input.AdmissionKey).Scan(&key, &run); err != nil {
		t.Fatal(err)
	}
	var originalRequest []byte
	if err = db.QueryRow(`SELECT request FROM dispatch_enqueue_submissions WHERE run_id=?`, run).Scan(&originalRequest); err != nil {
		t.Fatal(err)
	}
	if string(originalRequest) != string(sent) {
		t.Fatal("retained pending request bytes were rebuilt")
	}
	var receiptAfter []byte
	if err = h.store.DB().QueryRow(`SELECT receipt FROM dispatch_lifecycle_receipts WHERE effect_kind='acceptance'`).Scan(&receiptAfter); err != nil {
		t.Fatal(err)
	}
	if string(receiptAfter) != string(retainedReceipt) {
		t.Fatal("retained acceptance receipt was rebuilt")
	}
	identity := worker.WorkerIdentity{WorkerID: "binding-worker", Engines: []string{"engine"}, Labels: map[string]string{worker.ProjectRootLabel: h.root}}
	if response := h.Call(host.MethodWorkerRegister, host.WorkerRegisterParams{Identity: identity}); response.Error != nil {
		t.Fatal(response.Error)
	}
	response := h.Call(public.MethodWorkerLease, public.WorkerLeaseParams{ProcessDrainVersion: 1, ProcessHost: processRecoveryFixtureHost(t), RunContractVersion: 2})
	raw, err := host.DecodeDaemonResponse(public.MethodWorkerLease, &response)
	if err != nil {
		t.Fatal(err)
	}
	lease, err := public.DecodeWorkerLease(raw)
	if err != nil {
		t.Fatal(err)
	}
	if lease.Run.ProviderAdmissionKey != key || lease.Run.RunID != run || key != frozen.Key || run != frozen.Run.RunID {
		t.Fatal("grant differs from Service's journal-recorded accepted pair")
	}
	// Neither the retained admission nor its acceptance receipt gains this field.
	var admission map[string]json.RawMessage
	admissionRaw, err := json.Marshal(frozen.Run)
	if err != nil {
		t.Fatal(err)
	}
	if err = json.Unmarshal(admissionRaw, &admission); err != nil {
		t.Fatal(err)
	}
	if _, ok := admission["provider_admission_key"]; ok {
		t.Fatal("admission wire shape changed")
	}
	if !public.ValidLifecycleDigest(sentDigest) {
		t.Fatal("retained original request digest missing")
	}
}

type bindingRedispatchReads struct {
	*preparationOwnershipFixture
	hydrator hostexecutor.Hydrator
}

func (r bindingRedispatchReads) Hydrate(ctx context.Context, input map[string]any) (*hostexecutor.Quest, error) {
	return r.hydrator.Hydrate(ctx, input)
}

func TestProviderAdmissionKeyRedispatchPair(t *testing.T) {
	t.Parallel()
	h := startDaemonStdioSession(t, func(r *pluginserver.Registry, p *weftlocal.Plugin) ([]string, error) {
		pluginserver.RegisterDaemonWorkerHandlers(r, p)
		return pluginserver.RegisterDaemonDispatchMCPHandlers(r, p)
	})
	wrapped := &dispatchMCPTestHarness{daemonStdioSession: h}
	task := wrapped.seedTask(t, "binding-redispatch", model.TaskStatusEscalated)
	reads := bindingRedispatchReads{preparationOwnershipFixture: &preparationOwnershipFixture{dispatchMCPTestHarness: wrapped, taskID: task}, hydrator: runtimeexecutor.NewHydrator(h.store)}
	journalPath := filepath.Join(h.root, ".weft", "daemon.db")
	if err := os.MkdirAll(filepath.Dir(journalPath), 0700); err != nil {
		t.Fatal(err)
	}
	decisions, err := escalation.NewStore(journalPath)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = decisions.Close() }()
	first, err := decisions.CreateEscalation(t.Context(), &escalation.Escalation{TaskID: task, Question: "Choose first", ExecutorName: "engine", Metadata: map[string]string{}})
	if err != nil {
		t.Fatal(err)
	}
	resolver, err := process.NewProcessResolver(t.Context(), h.root, process.NewProcessProviderFromMap(map[string][]byte{"simple-pipeline": processfixture.SimplePipelineProcessYAML}))
	if err != nil {
		t.Fatal(err)
	}
	invoke := func(_ context.Context, method string, raw json.RawMessage) (json.RawMessage, error) {
		response := h.Call(method, raw)
		return host.DecodeDaemonResponse(method, &response)
	}
	queue := mcp.NewProtocolEnqueuer(invoke, func() []string { return []string{"engine"} })
	deps := dispatch.Deps{ProjectRoot: h.root, AdmissionJournal: admissionstore.New(journalPath), Enqueuer: queue, ProcessResolver: resolver, Hydration: &dispatch.DispatchDeps{Lifecycle: reads, Hydrator: reads}, EscalationProvider: decisions, ConsumerLiveness: reads}
	svc := dispatch.NewService(deps)
	input := dispatch.RedispatchInput{TaskID: task, Model: "fixture-model"}
	prepared, err := svc.PrepareRedispatch(t.Context(), input, dispatch.ConfigSnapshot{})
	if err != nil {
		t.Fatal(err)
	}
	defer prepared.FinalizeSession(t.Context())
	retry, err := dispatch.NewService(deps).PrepareRedispatch(t.Context(), input, dispatch.ConfigSnapshot{})
	if err != nil {
		t.Fatal(err)
	}
	defer retry.FinalizeSession(t.Context())
	firstOut, err := prepared.Submit(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	replay, err := retry.Submit(t.Context())
	if err != nil || replay.RunID != firstOut.RunID {
		t.Fatal("same decision retry changed run", err)
	}
	identity := worker.WorkerIdentity{WorkerID: "binding-worker", Engines: []string{"engine"}, Labels: map[string]string{worker.ProjectRootLabel: h.root}}
	if response := h.Call(host.MethodWorkerRegister, host.WorkerRegisterParams{Identity: identity}); response.Error != nil {
		t.Fatal(response.Error)
	}
	grant := func() public.WorkerLeaseResult {
		t.Helper()
		response := h.Call(public.MethodWorkerLease, public.WorkerLeaseParams{ProcessDrainVersion: 1, ProcessHost: processRecoveryFixtureHost(t), RunContractVersion: 2})
		raw, err := host.DecodeDaemonResponse(public.MethodWorkerLease, &response)
		if err != nil {
			t.Fatal(err)
		}
		lease, err := public.DecodeWorkerLease(raw)
		if err != nil {
			t.Fatal(err)
		}
		db, err := sql.Open("sqlite", journalPath)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = db.Close() }()
		var key string
		if err = db.QueryRow(`SELECT provider_admission_key FROM dispatch_admissions WHERE run_id=?`, lease.Run.RunID).Scan(&key); err != nil {
			t.Fatal(err)
		}
		if lease.Run.ProviderAdmissionKey != key {
			t.Fatal("redispatch key differs from journal")
		}
		return lease
	}
	old := grant()
	if old.Run.RunID != firstOut.RunID {
		t.Fatal("wrong first redispatch leased")
	}
	ctx := executor.WithLeaseBinding(t.Context(), executor.LeaseBinding{Run: old.Run, Lease: old.Run.Lease, ExecutionID: old.ExecutionID, TaskID: task})
	echo := public.BindingFromContext(ctx)
	// AC 9: no engine is launched by this direct-handler fixture.
	response := h.Call(public.MethodWorkerEscalate, public.WorkerEscalateParams{WorkerExecutionBinding: echo, LeaseToken: old.LeaseToken, ProcessDrain: &public.ProcessDrain{State: "proven_drained", Evidence: []execproc.ProcessEvidence{{Nonce: "redispatch-fixture", NotStarted: true, DrainKnown: true}}}, Event: executor.EscalationEvent{TaskID: task, Reason: executor.EscalationReasonHumanReviewRequest, Question: "Choose next", Metadata: map[string]string{"engine": "engine"}}})
	if response.Error != nil {
		t.Fatal(response.Error)
	}
	pending, err := decisions.ListPendingEscalations(t.Context())
	if err != nil || len(pending) != 1 || pending[0].ID == first.ID {
		t.Fatal("new decision occurrence missing", err)
	}
	next, err := dispatch.NewService(deps).PrepareRedispatch(t.Context(), input, dispatch.ConfigSnapshot{})
	if err != nil {
		t.Fatal(err)
	}
	defer next.FinalizeSession(t.Context())
	nextOut, err := next.Submit(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	fresh := grant()
	if fresh.Run.RunID != nextOut.RunID || fresh.Run.RunID == old.Run.RunID || fresh.Run.ProviderAdmissionKey == old.Run.ProviderAdmissionKey {
		t.Fatal("new decision inherited predecessor admission")
	}
}
