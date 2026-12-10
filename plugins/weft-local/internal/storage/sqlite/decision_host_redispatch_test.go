package sqlite_test

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	public "wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/transport"
	host "wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/internal/daemon/dispatch"
	"wefthq.dev/weft/internal/daemon/dispatch/admissionstore"
	"wefthq.dev/weft/internal/mcp"
	"wefthq.dev/weft/internal/process"
	local "wefthq.dev/weft/plugins/weft-local"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/service"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
	"wefthq.dev/weft/plugins/weft-local/pluginserver"
	"wefthq.dev/weft/plugins/weft-local/runtimeexecutor"
)

type nativeReadTrap struct {
	dispatch.DispatchLifecycle
	t *testing.T
}

func (n nativeReadTrap) Get(context.Context, string) (*dispatch.DispatchTask, error) {
	if n.t != nil {
		n.t.Error("split task status read forbidden")
	}
	return nil, errors.New("split task status read forbidden")
}
func (n nativeReadTrap) ProjectProcessNameForTask(context.Context, string) (string, error) {
	if n.t != nil {
		n.t.Error("split task policy read forbidden")
	}
	return "", errors.New("split task policy read forbidden")
}
func (nativeReadTrap) EscalatedState() string { return string(model.TaskStatusEscalated) }

type nativeConsumer struct{}

func (nativeConsumer) ProviderName() string { return "fixture" }
func (nativeConsumer) LastConsumerPulse(_ context.Context, root string) (host.WorkerLivenessResult, error) {
	now := time.Now()
	return host.WorkerLivenessResult{ProjectRoot: root, Found: true, LastSeen: &now}, nil
}

type denyNativeHistory struct{}

func (denyNativeHistory) AuthorizeDecisionHistory(context.Context, public.OutsideDecisionSource) error {
	return errors.New("no current audit principal")
}

type nativeStart struct{}

func (nativeStart) ResolveWorkflowStartState(context.Context, dispatch.WorkflowStartStateRequest) (dispatch.WorkflowStartStateAnswer, error) {
	return dispatch.WorkflowStartStateAnswer{StartState: "in_progress", ProcessName: "native-process", Source: "status"}, nil
}

const nativeWorkflow = `process: {name: native-process}
initial: in_progress
states:
 - {name: in_progress, executor_action: execute}
 - {name: completed, terminal: true, terminal_kind: success}
transitions:
 - {from: in_progress, to: [completed]}
gate_bindings: []
gates: {}
`

func nativeHostService(t *testing.T, change func(*nativeSettlementFixture), outage ...bool) (*nativeSettlementFixture, *dispatch.Service, *int) {
	t.Helper()
	f := newNativeSettlementFixture(t)
	if _, err := f.store.DB().Exec("DROP TABLE pending_escalations"); err != nil {
		t.Fatal(err)
	}
	task, err := f.store.GetTask(t.Context(), f.task)
	if err != nil {
		t.Fatal(err)
	}
	workflowPath := filepath.Join(f.root, ".weft", "process.yaml")
	if err := os.MkdirAll(filepath.Dir(workflowPath), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(workflowPath, []byte(nativeWorkflow), 0o600); err != nil {
		t.Fatal(err)
	}
	workflow := "native-process"
	if _, err = f.store.UpdateProject(t.Context(), task.ProjectID, model.UpdateProject{ProcessName: &workflow}); err != nil {
		t.Fatal(err)
	}
	p, b := nativePublicationProfile(t, f)
	registry := pluginserver.NewRegistry()
	if err = pluginserver.RegisterInactiveNativeDecisionProfile(registry, p, b); err != nil {
		t.Fatal(err)
	}
	contextReads := 0
	invoke := func(ctx context.Context, method string, raw json.RawMessage) (json.RawMessage, error) {
		if method == public.MethodOutsideDecisionContext && len(outage) > 0 && outage[0] {
			return nil, errors.New("native owner unavailable")
		}
		result, e := registry.HandleRequest(ctx, "native-host", host.ComponentDaemon, method, raw)
		if method == public.MethodOutsideDecisionContext && e == nil {
			contextReads++
			if change != nil {
				change(f)
			}
		}
		return result, e
	}
	resolver, err := process.NewProcessResolver(t.Context(), f.root, process.NewProcessProviderFromMap(map[string][]byte{workflow: []byte(nativeWorkflow)}))
	if err != nil {
		t.Fatal(err)
	}
	observer := mcp.NewProtocolDecisionObserver(invoke, f.root)
	deps := dispatch.Deps{ProjectRoot: f.root, AdmissionJournal: admissionstore.New(filepath.Join(f.root, "daemon.db")), Enqueuer: mcp.NewProtocolEnqueuer(invoke, func() []string { return []string{"fixture"} }), Hydration: &dispatch.DispatchDeps{Lifecycle: nativeReadTrap{t: t}, Hydrator: runtimeexecutor.NewHydrator(f.native)}, ProcessResolver: resolver, WorkflowStartStateResolver: nativeStart{}, ConsumerLiveness: nativeConsumer{}, EscalationProvider: f.native}
	deps, err = dispatch.WithNativeDecisionOwner(deps, mcp.NewProtocolDecisionBackend(invoke), observer.Backend)
	if err != nil {
		t.Fatal(err)
	}
	return f, dispatch.NewService(deps), &contextReads
}
func TestNativeRedispatchFreshContextAcceptsAndSettles(t *testing.T) {
	f, s, reads := nativeHostService(t, nil)
	prepared, err := s.PrepareRedispatch(t.Context(), dispatch.RedispatchInput{TaskID: f.task, Model: "model", Executor: "fixture"}, dispatch.ConfigSnapshot{})
	if err != nil {
		t.Fatal(err)
	}
	defer prepared.FinalizeSession(t.Context())
	if _, err = prepared.Submit(t.Context()); err != nil {
		t.Fatal(err)
	}
	if *reads != 1 {
		t.Fatalf("coherent context read %d times", *reads)
	}
	var resolutions int
	if err = f.store.DB().QueryRow("SELECT count(*) FROM decision_settlement_receipts").Scan(&resolutions); err != nil || resolutions != 1 {
		t.Fatalf("native-local provider settlement missing: %d/%v", resolutions, err)
	}
}
func TestNativeRedispatchStaleContextReachesReserve(t *testing.T) {
	f, s, reads := nativeHostService(t, func(f *nativeSettlementFixture) { changeProjectPolicy(t, f) })
	prepared, err := s.PrepareRedispatch(t.Context(), dispatch.RedispatchInput{TaskID: f.task, Model: "model", Executor: "fixture"}, dispatch.ConfigSnapshot{})
	if prepared != nil {
		prepared.FinalizeSession(t.Context())
	}
	var refusal *transport.ProtocolError
	if !errors.As(err, &refusal) || refusal.ErrorKind() != public.ErrorKindLifecycleConflict || *reads != 1 {
		t.Fatalf("stale context did not reach native Reserve fence: reads=%d err=%v", *reads, err)
	}
	var count int
	if err = f.store.DB().QueryRow("SELECT count(*) FROM dispatch_session_reservations").Scan(&count); err != nil || count != 0 {
		t.Fatalf("stale reservation effects: %d/%v", count, err)
	}
}

func TestNativeRedispatchUsesOneOwnerContext(t *testing.T) {
	f, s, reads := nativeHostService(t, nil)
	prepared, err := s.PrepareRedispatch(t.Context(), dispatch.RedispatchInput{TaskID: f.task, Model: "model", Executor: "fixture"}, dispatch.ConfigSnapshot{})
	if err != nil {
		t.Fatal(err)
	}
	prepared.FinalizeSession(t.Context())
	if *reads != 1 {
		t.Fatalf("expected one owner snapshot, got %d", *reads)
	}
}
func TestNativeLocalSettlementUsesProviderReceipts(t *testing.T) {
	f, s, reads := nativeHostService(t, nil)
	input := dispatch.RedispatchInput{TaskID: f.task, Model: "model", Executor: "fixture", AdmissionKey: "native-replay"}
	prepared, err := s.PrepareRedispatch(t.Context(), input, dispatch.ConfigSnapshot{})
	if err != nil {
		t.Fatal(err)
	}
	first, err := prepared.Submit(t.Context())
	prepared.FinalizeSession(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	again, err := s.PrepareRedispatch(t.Context(), input, dispatch.ConfigSnapshot{})
	if err != nil {
		t.Fatal(err)
	}
	second, err := again.Submit(t.Context())
	again.FinalizeSession(t.Context())
	if err != nil || first.RunID != second.RunID || *reads != 1 {
		t.Fatalf("frozen replay re-read owner or changed run: reads=%d err=%v", *reads, err)
	}
	var count int
	if err = f.store.DB().QueryRow("SELECT count(*) FROM decision_settlement_receipts").Scan(&count); err != nil || count != 1 {
		t.Fatalf("settlement replay allocated new evidence: %d/%v", count, err)
	}
}

func TestNativeRedispatchOwnerOutageRefusesBeforeReserve(t *testing.T) {
	f, s, _ := nativeHostService(t, nil, true)
	prepared, err := s.PrepareRedispatch(t.Context(), dispatch.RedispatchInput{TaskID: f.task, Model: "model", Executor: "fixture"}, dispatch.ConfigSnapshot{})
	if prepared != nil {
		prepared.FinalizeSession(t.Context())
		t.Fatal("outage prepared work")
	}
	if err == nil {
		t.Fatal("owner outage accepted")
	}
	var count int
	if err = f.store.DB().QueryRow("SELECT count(*) FROM dispatch_session_reservations").Scan(&count); err != nil || count != 0 {
		t.Fatalf("owner outage reserved work: %d/%v", count, err)
	}
	task, err := f.store.GetTask(t.Context(), f.task)
	if err != nil || task.Status != model.TaskStatusEscalated {
		t.Fatalf("outage reopened task: %+v/%v", task, err)
	}
}

func nativePublicationProfile(t *testing.T, f *nativeSettlementFixture) (*local.Plugin, *service.DecisionPublicationBackend) {
	t.Helper()
	p, err := local.New("", local.WithProjectRoot(f.root), local.WithNativeDecisionStore(f.native))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := p.Close(); err != nil {
			t.Error(err)
		}
	})
	tasks := func(tx storage.Store) *service.TaskService {
		return service.NewTaskService(service.DepsFromFullStore(tx))
	}
	key, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	attachment := public.AdhocAttachmentScope{Audience: "fixture-audience", ProviderNamespace: f.namespace, StoreID: "fixture-store", SourceRoot: f.root}
	adhoc := &service.AdhocTaskCoordinator{Store: f.native, Root: f.root, StoreID: attachment.StoreID, Attachment: attachment, TaskService: tasks, Bootstrap: public.AdhocIssuerBootstrap{Version: 1, Audience: attachment.Audience, Keys: map[string]public.AdhocVerificationKey{"fixture-key": {IssuerID: "fixture-issuer", IssuerEpoch: "fixture-epoch", Audience: attachment.Audience, PublicKey: key}}}}
	b := &service.DecisionPublicationBackend{Store: f.native, Worker: sqlite.NewSQLiteTaskLeaserWithProjectRoot(f.store.DB(), "fixture-worker", f.root, []string{"fixture"}), Adhoc: adhoc, Tasks: tasks, History: denyNativeHistory{}}
	return p, b
}

func TestNativeDecisionProfileRejectsMissingPublicationPorts(t *testing.T) {
	f := newNativeSettlementFixture(t)
	p, b := nativePublicationProfile(t, f)
	for name, remove := range map[string]func(*service.DecisionPublicationBackend){
		"store":        func(v *service.DecisionPublicationBackend) { v.Store = nil },
		"worker":       func(v *service.DecisionPublicationBackend) { v.Worker = nil },
		"adhoc":        func(v *service.DecisionPublicationBackend) { v.Adhoc = nil },
		"tasks":        func(v *service.DecisionPublicationBackend) { v.Tasks = nil },
		"history":      func(v *service.DecisionPublicationBackend) { v.History = nil },
		"signed-owner": func(v *service.DecisionPublicationBackend) { copy := *v.Adhoc; copy.Store = nil; v.Adhoc = &copy },
	} {
		t.Run(name, func(t *testing.T) {
			copy := *b
			remove(&copy)
			r := pluginserver.NewRegistry()
			if err := pluginserver.RegisterInactiveNativeDecisionProfile(r, p, &copy); err == nil {
				t.Fatal("incomplete backend registered")
			}
			if _, err := r.HandleRequest(t.Context(), "absent", host.ComponentDaemon, public.MethodOutsideDecisionContract, json.RawMessage(`{"version":1}`)); err == nil {
				t.Fatal("incomplete backend advertised contract")
			}
		})
	}
	r := pluginserver.NewRegistry()
	if err := pluginserver.RegisterInactiveNativeDecisionProfile(r, p, b); err != nil {
		t.Fatal(err)
	}
	b.Worker = nil
	if _, err := r.HandleRequest(t.Context(), "changed-profile", host.ComponentDaemon, public.MethodOutsideDecisionContract, json.RawMessage(`{"version":1}`)); err == nil {
		t.Fatal("changed backend retained stale capability assertion")
	}
}

func TestNativeRedispatchWorkflowChangedAfterReserveRefuses(t *testing.T) {
	f, s, _ := nativeHostService(t, nil)
	prepared, err := s.PrepareRedispatch(t.Context(), dispatch.RedispatchInput{TaskID: f.task, Model: "model", Executor: "fixture"}, dispatch.ConfigSnapshot{})
	if err != nil {
		t.Fatal(err)
	}
	defer prepared.FinalizeSession(t.Context())
	changeProjectPolicy(t, f)
	_, err = prepared.Submit(t.Context())
	if err == nil {
		t.Fatal("guarded wire acceptance ignored changed workflow")
	}
	var count int
	if err = f.store.DB().QueryRow("SELECT count(*) FROM task_queue").Scan(&count); err != nil || count != 0 {
		t.Fatalf("changed policy enqueued work: %d/%v", count, err)
	}
	if err = f.store.DB().QueryRow("SELECT count(*) FROM dispatch_lifecycle_receipts WHERE effect_kind='acceptance'").Scan(&count); err != nil || count != 0 {
		t.Fatalf("changed policy recorded acceptance: %d/%v", count, err)
	}
}
