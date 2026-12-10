package weftlocal

import (
	"errors"
	"strings"
	"testing"
	"wefthq.dev/weft/core/plugin/transport"

	"wefthq.dev/weft/core/plugin/daemonproto"
	hostproto "wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/runtimeinit"
	"wefthq.dev/weft/plugins/weft-local/internal/service"
)

func TestDaemonLifecycleFactoryUsesExistingLazyStore(t *testing.T) {
	root := t.TempDir()
	p, err := New(initializeLazyStoreRoot(t, root), WithProjectRoot(root))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = p.Close() }()
	if _, err := p.store.(*lazyStore).resolve(); err != nil {
		t.Fatal(err)
	}
	backend, err := p.DaemonCapabilities().NewDispatchLifecycleBackend()
	if err != nil {
		t.Fatalf("missing provider transaction factory: %v", err)
	}
	// The production factory now includes guarded atomic admission support.
	contract, err := backend.Contract(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if contract.Acceptance != "atomic-enqueue-v1" {
		t.Fatal("factory omitted guarded acceptance guarantee")
	}
	project, err := p.store.CreateProject(t.Context(), model.CreateProject{Name: "factory"})
	if err != nil {
		t.Fatal(err)
	}
	task, err := p.store.CreateTask(t.Context(), model.CreateTask{ProjectID: project.ID, Title: "same store"})
	if err != nil {
		t.Fatal(err)
	}
	leaser, err := p.DaemonCapabilities().NewTaskLeaser("reader", root, []string{"codex", "engine"})
	if err != nil {
		t.Fatal(err)
	}
	ns, err := leaser.DedupNamespaceID(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	grant, err := backend.Reserve(t.Context(), daemonproto.WorkSessionReserveParams{Version: 1, PreparationID: "factory-preparation", ExpectedProviderNamespace: ns, Begin: daemonproto.DispatchSessionBegin{TaskID: task.ID, RepoRoot: root, AgentID: "daemon", ExecutionSource: "enqueue", Metadata: map[string]string{}}})
	if err != nil {
		t.Fatal(err)
	}
	_, err = backend.Reserve(t.Context(), daemonproto.WorkSessionReserveParams{Version: 1, PreparationID: "rival-preparation", ExpectedProviderNamespace: ns, Begin: daemonproto.DispatchSessionBegin{TaskID: task.ID, RepoRoot: root, AgentID: "daemon", ExecutionSource: "enqueue", Metadata: map[string]string{}}})
	var refusal *transport.ProtocolError
	if !errors.As(err, &refusal) || refusal.ErrorKind() != daemonproto.ErrorKindSessionReserved {
		t.Fatalf("reservation classifier lost before bridge: %v", err)
	}
	binding := daemonproto.DispatchLifecycleBinding{AuthorityID: "authority", Scope: "scope", AdmissionKey: "key", ProviderAdmissionKey: "provider-key", RunID: "run", InputDigest: strings.Repeat("c", 64), TaskID: task.ID, SessionID: grant.SessionID, PreparationID: grant.PreparationID, RepoRoot: root}
	opened, err := backend.Open(t.Context(), daemonproto.DispatchLifecycleOpenParams{Version: 1, Binding: binding, Generation: "1", ClaimID: "claim", OwnershipToken: grant.OwnershipToken, ExpectedProviderNamespace: ns})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = backend.Read(t.Context(), daemonproto.DispatchLifecycleReadParams{Version: 1, Binding: binding, Handle: opened.Handle, ExpectedProviderNamespace: ns}); err != nil {
		t.Fatal(err)
	}
	ws, err := p.store.GetWorkSession(t.Context(), grant.SessionID)
	if err != nil || ws.TaskID != task.ID {
		t.Fatalf("factory opened a different store: %v", err)
	}
}

func TestDaemonLifecycleFactoryBindsPolicyToWriter(t *testing.T) {
	for _, embedded := range []bool{false, true} {
		name := "daemon"
		if embedded {
			name = "embedded"
		}
		t.Run(name, func(t *testing.T) { testLifecycleFactoryBindsPolicyToWriter(t, embedded) })
	}
}
func testLifecycleFactoryBindsPolicyToWriter(t *testing.T, embedded bool) {
	root := t.TempDir()
	p, err := New(initializeLazyStoreRoot(t, root), WithProjectRoot(root))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = p.Close() }()
	project, err := p.store.CreateProject(t.Context(), model.CreateProject{Name: "policy binding"})
	if err != nil {
		t.Fatal(err)
	}
	task, err := p.store.CreateTask(t.Context(), model.CreateTask{ProjectID: project.ID, Title: "redispatch"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = p.services.entity.Tasks.TransitionTaskAndClearClaim(t.Context(), task.ID, service.TaskClearClaimCommand{Status: model.TaskStatusEscalated, Reason: "initial escalation", Force: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := p.store.(*lazyStore).resolve(); err != nil {
		t.Fatal(err)
	}
	backend, err := p.DaemonCapabilities().NewDispatchLifecycleBackend()
	if embedded {
		backend = runtimeinit.NewRootTaskService(p.store, root, false).NewDispatchLifecycleBackend(p.store)
	}
	if err != nil {
		t.Fatal(err)
	}
	leaser, err := p.DaemonCapabilities().NewTaskLeaser("reader", root, []string{"codex", "engine"})
	if err != nil {
		t.Fatal(err)
	}
	ns, err := leaser.DedupNamespaceID(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	grant, err := backend.Reserve(t.Context(), daemonproto.WorkSessionReserveParams{Version: 1, PreparationID: "policy-preparation", ExpectedProviderNamespace: ns, Begin: daemonproto.DispatchSessionBegin{TaskID: task.ID, RepoRoot: root, AgentID: "daemon", ExecutionSource: "redispatch", Metadata: map[string]string{}}})
	if err != nil {
		t.Fatal(err)
	}
	binding := daemonproto.DispatchLifecycleBinding{AuthorityID: "authority", Scope: "scope", AdmissionKey: "key", ProviderAdmissionKey: "provider-key", RunID: "run", InputDigest: strings.Repeat("d", 64), TaskID: task.ID, EscalationID: "escalation", SessionID: grant.SessionID, PreparationID: grant.PreparationID, RepoRoot: root}
	opened, err := backend.Open(t.Context(), daemonproto.DispatchLifecycleOpenParams{Version: 1, Binding: binding, Generation: "1", ClaimID: "claim", OwnershipToken: grant.OwnershipToken, ExpectedProviderNamespace: ns})
	if err != nil {
		t.Fatal(err)
	}
	for _, kind := range []string{"reopen", "seal_rejected", "restore", "abandon"} {
		command := daemonproto.DispatchLifecycleCommand{Kind: kind}
		if kind == "reopen" || kind == "restore" {
			actor, reason := hostproto.RedispatchClaimant, "retry"
			command.Actor = &actor
			command.Reason = &reason
		}
		digest, e := daemonproto.DispatchLifecycleCommandDigest(binding, command)
		if e != nil {
			t.Fatal(e)
		}
		if _, e = backend.Apply(t.Context(), daemonproto.DispatchLifecycleApplyParams{Version: 1, Binding: binding, Handle: opened.Handle, EffectID: "policy-" + kind, CommandDigest: digest, Command: command, ExpectedProviderNamespace: ns}); e != nil {
			t.Fatalf("policy-bound %s: %v", kind, e)
		}
	}
}
