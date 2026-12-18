package pluginserver

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"wefthq.dev/weft/core/executor"
	public "wefthq.dev/weft/core/plugin/daemonproto"
	host "wefthq.dev/weft/internal/daemon/daemonproto"
	local "wefthq.dev/weft/plugins/weft-local"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/queuepayload"
	"wefthq.dev/weft/plugins/weft-local/internal/service"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
	"wefthq.dev/weft/plugins/weft-local/internal/testutil/poolidentity"
)

type nativeWorkerCaptureFixture struct {
	audit       *executionMutationAudit
	runtime     *daemonWorkerBackend
	adapter     *nativeWorkerDecisionBackend
	backend     *service.DecisionPublicationBackend
	registry    *Registry
	plugin      *local.Plugin
	selection   public.OutsideDecisionSelectionAuthorizeParams
	publication public.OutsideDecisionPublishParams
	binding     executor.LeaseBinding
}
type nativeCaptureHistory struct{}
type nativeCaptureAudit struct{}

func (nativeCaptureHistory) AuthorizeDecisionHistory(ctx context.Context, _ public.OutsideDecisionSource) error {
	if ctx.Value(nativeCaptureAudit{}) != true {
		return public.ErrorWithKind("CONFLICT", "independent reader required", public.ErrorKindLifecycleFenced)
	}
	return nil
}

// Kernel identity and the complete worker RPC acquisition are tested separately
// by TestNativeDecisionWirePublicationAndIndependentHistory. This fixture drives
// the real native acquisition/capture owner directly, without a process census.
func newNativeWorkerCapture(t *testing.T, audit *executionMutationAudit) *nativeWorkerCaptureFixture {
	t.Helper()
	if !audit.requireRegistered(t) {
		return nil
	}
	t.Cleanup(func() { audit.check(t) })
	root := t.TempDir()
	store, err := sqlite.New(filepath.Join(root, "native.db"), root, false)
	if err != nil {
		t.Fatal(err)
	}
	native := store.DecisionContextStore()
	p, err := local.New("", local.WithProjectRoot(root), local.WithNativeDecisionStore(native))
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
	project, err := service.NewProjectService(store).Create(t.Context(), model.CreateProject{Name: "native publication"})
	if err != nil {
		t.Fatal(err)
	}
	task, err := tasks(native).Create(t.Context(), model.CreateTask{ProjectID: project.ID, Title: "choose", Status: string(model.TaskStatusTodo)})
	if err != nil {
		t.Fatal(err)
	}
	namespace, err := sqlite.NewSQLiteTaskLeaserWithProjectRoot(store.DB(), "owner", root, []string{"engine"}).DedupNamespaceID(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	key, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	attachment := public.AdhocAttachmentScope{Audience: "fixture-audience", ProviderNamespace: namespace, StoreID: "fixture-store", SourceRoot: root}
	backend := &service.DecisionPublicationBackend{Store: native, Worker: sqlite.NewSQLiteTaskLeaserWithProjectRoot(store.DB(), "owner", root, []string{"engine"}), Tasks: tasks, History: nativeCaptureHistory{}, Adhoc: &service.AdhocTaskCoordinator{Store: native, Root: root, StoreID: attachment.StoreID, Attachment: attachment, TaskService: tasks, Bootstrap: public.AdhocIssuerBootstrap{Version: 1, Audience: attachment.Audience, Keys: map[string]public.AdhocVerificationKey{"key": {IssuerID: "issuer", IssuerEpoch: "epoch", Audience: attachment.Audience, PublicKey: key}}}}}
	r := NewRegistry()
	// Inspect the same adapter and lazy runtime installed by the public factory.
	adapter, err := registerInactiveNativeDecisionProfile(r, p, backend)
	if err != nil {
		t.Fatal(err)
	}
	runtime, err := adapter.registration.backend.resolve()
	if err != nil {
		t.Fatal(err)
	}
	audit.track(t, runtime)
	raw, err := json.Marshal(bindingRegisterParams("owner", root))
	if err != nil {
		t.Fatal(err)
	}
	if _, err = r.HandleRequest(t.Context(), "register", host.ComponentDaemon, host.MethodWorkerRegister, raw); err != nil {
		t.Fatal(err)
	}
	payload, err := queuepayload.EncodeQueuePayload(queuepayload.Spec{TaskSpec: json.RawMessage(`{"prompt":"choose"}`), RequiredEngine: "engine"})
	if err != nil {
		t.Fatal(err)
	}
	if err = runtime.requestBinding(t.Context()).leaser.Enqueue(t.Context(), sqlite.QueueTaskRecord{AdmissionKey: poolidentity.Key(), Run: poolidentity.Admission(), TaskID: task.ID, RawPayload: payload}); err != nil {
		t.Fatal(err)
	}
	admitted, done := runtime.beginWorkerRequest(t.Context())
	leased, err := runtime.leasePrepared(admitted, runtime.requestBinding(admitted), 2)
	done()
	if err != nil {
		t.Fatal(err)
	}
	lease, err := public.DecodeWorkerLease(leased)
	if err != nil || lease.ExecutionID == "" {
		t.Fatal("native acquisition", err)
	}
	binding := executor.LeaseBinding{ExecutionID: lease.ExecutionID, TaskID: lease.TaskID, Run: lease.Run, Lease: lease.Run.Lease}
	raw, err = os.ReadFile("../../../core/plugin/daemonproto/conformancetest/testdata/outside_decision/selection_authorize_request.json")
	if err != nil {
		t.Fatal(err)
	}
	selection, err := public.DecodeOutsideDecisionSelectionAuthorizeParams(raw)
	if err != nil {
		t.Fatal(err)
	}
	a := selection.Authority.Worker
	a.Run, a.ExecutionID, a.Lease, a.LeaseToken = lease.Run, lease.ExecutionID, lease.Run.Lease, lease.LeaseToken
	a.Source.Admission = public.OutsideDecisionAdmissionIdentity{ProviderNamespace: namespace, RepoRoot: root, ProviderAdmissionKey: lease.Run.ProviderAdmissionKey, RunID: lease.Run.RunID}
	a.Source.EntityRef, a.Source.Attempt, a.Source.ExecutionID, a.Source.LeaseGeneration = lease.TaskID, lease.Run.Attempt, lease.ExecutionID, lease.LeaseGeneration
	a.Source.LeaseReferenceDigest, err = public.OutsideDecisionLeaseDigest(namespace, a.Lease)
	if err != nil {
		t.Fatal(err)
	}
	selection.ExpectedProviderNamespace = namespace
	selection.Event.RunID, selection.Event.Attempt, selection.Event.LeaseGeneration = lease.Run.RunID, lease.Run.Attempt, lease.LeaseGeneration
	event, err := executor.DecodeOutsideDecisionSelected(selection.Event.Payload)
	if err != nil {
		t.Fatal(err)
	}
	event.ProviderNamespace, event.EntityRef = namespace, lease.TaskID
	source := public.OutsideDecisionSourceFromWorker(a.Source)
	event.SourceBinding, err = json.Marshal(source)
	if err != nil {
		t.Fatal(err)
	}
	body, err := json.Marshal(executor.EscalationEvent{TaskID: lease.TaskID, Reason: executor.EscalationReasonHumanReviewRequest, Question: "Choose?", Options: []string{"retry"}, Metadata: map[string]string{}})
	if err != nil {
		t.Fatal(err)
	}
	publication := public.OutsideDecisionPublishParams{Version: 1, ExpectedProviderNamespace: namespace, Authority: selection.Authority, OutcomeID: selection.OutcomeID, SelectedEventID: selection.Event.EventID, Payload: body}
	publication.RequestDigest, err = public.OutsideDecisionPublicationDigest(source, publication.OutcomeID, publication.SelectedEventID, body)
	if err != nil {
		t.Fatal(err)
	}
	event.RequestDigest = publication.RequestDigest
	selection.Event.Payload, err = json.Marshal(event)
	if err != nil {
		t.Fatal(err)
	}
	selection.PublicationDigest = publication.RequestDigest
	selection.EventDigest, err = public.OutsideDecisionEventDigest(selection.Event)
	if err != nil {
		t.Fatal(err)
	}
	return &nativeWorkerCaptureFixture{audit: audit, runtime: runtime, adapter: adapter, backend: backend, registry: r, plugin: p, selection: selection, publication: publication, binding: binding}
}

func TestNativeWorkerDecisionCapturedEffects(t *testing.T) {
	f := newNativeWorkerCapture(t, newExecutionMutationAudit())
	if _, err := f.backend.Store.DB().Exec(`DROP TABLE pending_escalations`); err != nil {
		t.Fatal(err)
	}
	// An authenticated DTO is not a substitute for the registration's capture.
	unknown := *f.selection.Authority.Worker
	unknown.ExecutionID = "unknown-execution"
	if err := f.adapter.withWorker(t.Context(), &unknown, func(context.Context, *service.DecisionPublicationBackend) error {
		t.Fatal("unknown capture admitted")
		return nil
	}); err == nil {
		t.Fatal("missing capture accepted")
	}
	changed := *f.selection.Authority.Worker
	changed.Run.ProviderAdmissionKey = "foreign-admission-key"
	if err := f.adapter.withWorker(t.Context(), &changed, func(context.Context, *service.DecisionPublicationBackend) error {
		t.Fatal("caller run replaced captured binding")
		return nil
	}); err == nil {
		t.Fatal("changed run admitted")
	}
	raw, err := json.Marshal(f.selection)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = f.registry.HandleRequest(t.Context(), "select", host.ComponentDaemon, public.MethodOutsideDecisionSelectionAuthorize, raw); err != nil {
		t.Fatal(err)
	}
	raw, err = json.Marshal(f.publication)
	if err != nil {
		t.Fatal(err)
	}
	first, err := f.registry.HandleRequest(t.Context(), "publish", host.ComponentDaemon, public.MethodOutsideDecisionPublish, raw)
	if err != nil {
		t.Fatal(err)
	}
	second, err := f.registry.HandleRequest(t.Context(), "replay", host.ComponentDaemon, public.MethodOutsideDecisionPublish, raw)
	if err != nil || !reflect.DeepEqual(first, second) {
		t.Fatal("original replay", err)
	}
	f.runtime.mu.Lock()
	settled := f.runtime.executions[f.binding.ExecutionID].settled
	f.runtime.mu.Unlock()
	if !settled {
		t.Fatal("native commit did not retire captured execution")
	}
	task, err := f.backend.Store.GetTask(t.Context(), f.binding.TaskID)
	if err != nil || task.Status != model.TaskStatusEscalated {
		t.Fatal("task not paused", err)
	}
	var n int
	if err = f.backend.Store.DB().QueryRow(`SELECT count(*) FROM task_decisions`).Scan(&n); err != nil || n != 1 {
		t.Fatal("native decision missing", n, err)
	}
	if err = RegisterInactiveNativeDecisionProfile(f.registry, f.plugin, f.backend); err == nil {
		t.Fatal("second worker runtime replaced original registration")
	}
}

func TestNativeWorkerDecisionRetainsMutationAndRegistration(t *testing.T) {
	f := newNativeWorkerCapture(t, newExecutionMutationAudit())
	before := f.runtime.snapshotBinding()
	err := f.adapter.withWorker(t.Context(), f.selection.Authority.Worker, func(ctx context.Context, backend *service.DecisionPublicationBackend) error {
		captured, ok := executor.LeaseBindingFromContext(ctx)
		if !ok || !captured.Equal(f.binding) || backend.Worker != before.leaser {
			t.Fatal("effect did not borrow registered authority")
		}
		executionMutations.Lock()
		gate := executionMutations.entries[executionMutationKey{backend: f.runtime, binding: f.binding.Canonical()}]
		held := gate != nil && len(gate.token) == 0
		executionMutations.Unlock()
		if !held {
			t.Fatal("native effect escaped existing mutation gate")
		}
		if f.runtime.registrationGate.TryLock() {
			f.runtime.registrationGate.Unlock()
			t.Fatal("registration admission released before native effect")
		}
		return errors.New("effect refused")
	})
	if err == nil || f.runtime.snapshotBinding() != before {
		t.Fatal("failed effect changed registration", err)
	}
	assertExecutionMutationGatesEmpty(t, f.audit)
}

func TestNativeWorkerLegacyStartupUnchanged(t *testing.T) {
	f := newNativeWorkerCapture(t, newExecutionMutationAudit())
	if _, err := f.backend.Store.DB().Exec(`DROP TABLE pending_escalations`); err != nil {
		t.Fatal(err)
	}
	legacy, err := local.New("", local.WithProjectRoot(f.backend.Store.WorkflowProjectRoot()), local.WithStore(f.backend.Store.SQLiteStore))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := legacy.Close(); err != nil {
			t.Error(err)
		}
	})
	backend, err := newTestDaemonWorkerBackend(legacy)
	if backend != nil {
		f.audit.track(t, backend)
	}
	if err == nil {
		t.Fatal("ordinary constructor skipped legacy outbox startup")
	}
}

func TestNativeWorkerDecisionIndependentHistory(t *testing.T) {
	f := newNativeWorkerCapture(t, newExecutionMutationAudit())
	if _, err := f.adapter.SelectionAuthorize(t.Context(), f.selection); err != nil {
		t.Fatal(err)
	}
	original, err := f.adapter.Publish(t.Context(), f.publication)
	if err != nil {
		t.Fatal(err)
	}
	request := public.OutsideDecisionPublicationReadParams{Version: 1, ExpectedProviderNamespace: f.publication.ExpectedProviderNamespace, Reader: public.OutsideDecisionHistoryReader{Source: public.OutsideDecisionSourceFromWorker(f.publication.Authority.Worker.Source)}, OutcomeID: f.publication.OutcomeID, RequestDigest: f.publication.RequestDigest}
	raw, err := json.Marshal(request)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = f.registry.HandleRequest(t.Context(), "unauthorized", host.ComponentDaemon, public.MethodOutsideDecisionPublicationRead, raw); err == nil {
		t.Fatal("receipt identifiers replaced independent authority")
	}
	ctx := context.WithValue(t.Context(), nativeCaptureAudit{}, true)
	data, err := f.registry.HandleRequest(ctx, "authorized", host.ComponentDaemon, public.MethodOutsideDecisionPublicationRead, raw)
	if err != nil {
		t.Fatal(err)
	}
	found, err := public.DecodeOutsideDecisionPublicationReadResult(data)
	if err != nil || !found.Found || len(found.Receipts) != 1 || !reflect.DeepEqual(found.Receipts[0], original.Receipt) {
		t.Fatal("independent read lost original receipt", err)
	}
}
