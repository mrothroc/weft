package weftlocal

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"

	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/transport"
	hostproto "wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/internal/mcp"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/testutil/poolidentity"
)

func TestDaemonGuardedIngressRefusesBeforeOpeningStore(t *testing.T) {
	root := t.TempDir()
	path := initializeLazyStoreRoot(t, root)
	p, err := New(path, WithProjectRoot(root))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = p.Close() }()
	req := mcp.EnqueueRequest{AdmissionKey: "legacy-key", Run: poolidentity.Admission(), TaskID: "legacy-task", TaskSpec: []byte(`{}`), RequiredEngine: "codex", Contract: daemonproto.EnqueueContract{ExecutionTimeout: "30m"}}
	request, err := json.Marshal(req)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(hostproto.EnqueueParams{RunContractVersion: 1, Request: request, AvailableExecutors: []string{"codex"}})
	if err != nil {
		t.Fatal(err)
	}
	_, err = p.HandleComponentRequest(t.Context(), hostproto.ComponentDaemon, hostproto.MethodEnqueue, raw)
	if err == nil {
		t.Error("tokenless enqueue was accepted")
	}
	if _, err = os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("guard refusal opened provider store: %v", err)
	}
}
func guardedPluginAdmission(t *testing.T, p *Plugin, engine string) (hostproto.EnqueueParams, mcp.EnqueueRequest) {
	t.Helper()
	ctx := context.Background()
	root := t.TempDir()
	project, err := p.store.CreateProject(ctx, model.CreateProject{Name: "guarded ingress"})
	if err != nil {
		t.Fatal(err)
	}
	task, err := p.store.CreateTask(ctx, model.CreateTask{ProjectID: project.ID, Title: "guarded task"})
	if err != nil {
		t.Fatal(err)
	}
	leaser, err := p.DaemonCapabilities().NewTaskLeaser("reader", root, []string{"codex", "engine"})
	if err != nil {
		t.Fatal(err)
	}
	ns, err := leaser.DedupNamespaceID(ctx)
	if err != nil {
		t.Fatal(err)
	}
	backend, err := p.DaemonCapabilities().NewDispatchLifecycleBackend()
	if err != nil {
		t.Fatal(err)
	}
	grant, err := backend.Reserve(ctx, daemonproto.WorkSessionReserveParams{Version: 1, PreparationID: poolidentity.Key(), ExpectedProviderNamespace: ns, Begin: daemonproto.DispatchSessionBegin{TaskID: task.ID, RepoRoot: root, AgentID: "daemon", ExecutionSource: "enqueue", Metadata: map[string]string{}}})
	if err != nil {
		t.Fatal(err)
	}
	req := mcp.EnqueueRequest{AdmissionKey: poolidentity.Key(), Run: poolidentity.Admission(), TaskID: task.ID, RequiredEngine: engine, Labels: map[string]string{"project_root": root}, Contract: daemonproto.EnqueueContract{ExecutionTimeout: "30m"}}
	req.TaskSpec, err = json.Marshal(map[string]any{"context": map[string]any{"extra": map[string]string{"work_session_id": grant.SessionID}}})
	if err != nil {
		t.Fatal(err)
	}
	binding := daemonproto.DispatchLifecycleBinding{AuthorityID: "authority", Scope: root, AdmissionKey: req.AdmissionKey, ProviderAdmissionKey: req.AdmissionKey, RunID: req.Run.RunID, InputDigest: strings.Repeat("a", 64), TaskID: task.ID, SessionID: grant.SessionID, PreparationID: grant.PreparationID, RepoRoot: root}
	opened, err := backend.Open(ctx, daemonproto.DispatchLifecycleOpenParams{Version: 1, Binding: binding, Generation: "1", ClaimID: "claim", OwnershipToken: grant.OwnershipToken, ExpectedProviderNamespace: ns})
	if err != nil {
		t.Fatal(err)
	}
	request, err := json.Marshal(req)
	if err != nil {
		t.Fatal(err)
	}
	digest, err := daemonproto.DispatchRequestDigest(request)
	if err != nil {
		t.Fatal(err)
	}
	return hostproto.EnqueueParams{RunContractVersion: 1, Request: request, AvailableExecutors: []string{engine}, ExpectedDedupNamespaceID: ns, LifecycleBinding: &binding, LifecycleHandle: &opened.Handle, AcceptanceEffectID: poolidentity.Key(), RequestDigest: digest, SessionOwnershipToken: grant.OwnershipToken}, req
}
func TestDaemonGuardedIngressReturnsDurableReceipt(t *testing.T) {
	p := testPlugin(t)
	envelope, _ := guardedPluginAdmission(t, p, "codex")
	raw, err := json.Marshal(envelope)
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		result, e := p.HandleComponentRequest(t.Context(), hostproto.ComponentDaemon, hostproto.MethodEnqueue, raw)
		if e != nil {
			t.Fatal(e)
		}
		if _, e = hostproto.DecodeGuardedEnqueueResult(result, envelope); e != nil {
			t.Fatalf("ingress accepted without verified receipt: %v", e)
		}
	}
	backend, err := p.DaemonCapabilities().NewDispatchLifecycleBackend()
	if err != nil {
		t.Fatal(err)
	}
	contract, err := backend.Contract(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := json.Marshal(contract)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = daemonproto.DecodeDispatchLifecycleContractResult(encoded); err != nil {
		t.Fatal(err)
	}
	// Safe diagnostics must not render a bearer on refusal.
	envelope.SessionOwnershipToken = "ownership-private-canary"
	raw, err = json.Marshal(envelope)
	if err != nil {
		t.Fatal(err)
	}
	_, err = p.HandleComponentRequest(t.Context(), hostproto.ComponentDaemon, hostproto.MethodEnqueue, raw)
	var refusal *transport.ProtocolError
	if !errors.As(err, &refusal) || strings.Contains(err.Error(), "ownership-private-canary") {
		t.Fatalf("unsafe ownership refusal: %v", err)
	}
}

func TestDaemonGuardedIngressRejectsUnknownRequestBeforeOpening(t *testing.T) {
	root := t.TempDir()
	path := initializeLazyStoreRoot(t, root)
	p, err := New(path, WithProjectRoot(root))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = p.Close() }()
	run := poolidentity.Admission()
	request, err := json.Marshal(map[string]any{"task_id": "task", "admission_key": "key", "run_admission": run, "task_spec": []byte(`{}`), "required_engine": "codex", "labels": map[string]string{"project_root": root}, "contract": map[string]string{"execution_timeout": "30m"}, "payload-private-canary": true})
	if err != nil {
		t.Fatal(err)
	}
	digest, err := daemonproto.DispatchRequestDigest(request)
	if err != nil {
		t.Fatal(err)
	}
	binding := daemonproto.DispatchLifecycleBinding{AuthorityID: "authority", Scope: root, AdmissionKey: "key", ProviderAdmissionKey: "key", RunID: run.RunID, InputDigest: strings.Repeat("a", 64), TaskID: "task", SessionID: "session", PreparationID: "preparation", RepoRoot: root}
	raw, err := json.Marshal(hostproto.EnqueueParams{RunContractVersion: 1, Request: request, AvailableExecutors: []string{"codex"}, ExpectedDedupNamespaceID: "namespace", LifecycleBinding: &binding, LifecycleHandle: &daemonproto.DispatchLifecycleHandle{Generation: "1", ClaimID: "claim", Token: "handle-private-canary"}, AcceptanceEffectID: "effect", RequestDigest: digest, SessionOwnershipToken: "ownership-private-canary"})
	if err != nil {
		t.Fatal(err)
	}
	_, err = p.HandleComponentRequest(t.Context(), hostproto.ComponentDaemon, hostproto.MethodEnqueue, raw)
	if err == nil || strings.Contains(err.Error(), "private-canary") {
		t.Fatalf("unsafe full-request refusal: %v", err)
	}
	if _, err = os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("unknown request field opened store: %v", err)
	}
}
