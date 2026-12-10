package sqlite_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync/atomic"
	"testing"

	"wefthq.dev/weft/core/executor"
	coreproto "wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/transport"
	"wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/internal/daemon/daemonproto"
	weftlocal "wefthq.dev/weft/plugins/weft-local"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/service"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
	"wefthq.dev/weft/plugins/weft-local/internal/testutil/poolidentity"
	"wefthq.dev/weft/plugins/weft-local/pluginserver"
)

type rebindBusyBridge struct {
	registry *pluginserver.Registry
	trace    *sqlite.RenewalSQLTrace
	taskID   string
	lease    coreproto.WorkerLeaseResult
	ref      executor.LeaseRef
}

func newRebindBusyBridge(t *testing.T) *rebindBusyBridge {
	t.Helper()
	root := t.TempDir()
	store, trace := sqlite.NewRenewalTraceStoreForTest(t, root)
	plugin, err := weftlocal.New("", weftlocal.WithStore(store), weftlocal.WithProjectRoot(root))
	if err != nil {
		t.Fatal(err)
	}
	registry := pluginserver.NewRegistry()
	pluginserver.RegisterDaemonWorkerHandlers(registry, plugin)
	b := &rebindBusyBridge{registry: registry, trace: trace}
	if _, err := b.call(daemonproto.MethodWorkerRegister, daemonproto.WorkerRegisterParams{Identity: worker.WorkerIdentity{Engines: []string{"codex", "engine"}, WorkerID: "holder", Labels: map[string]string{worker.ProjectRootLabel: root}}}); err != nil {
		t.Fatal(err)
	}
	project, err := service.NewProjectService(store).Create(t.Context(), model.CreateProject{Name: "rebind transient"})
	if err != nil {
		t.Fatal(err)
	}
	task, err := service.NewTaskService(service.DepsFromFullStore(store)).Create(t.Context(), model.CreateTask{ProjectID: project.ID, Title: "rebind", Status: "todo"})
	if err != nil {
		t.Fatal(err)
	}
	b.taskID = task.ID
	leaser := sqlite.NewSQLiteTaskLeaserWithProjectRoot(store.DB(), "holder", root, []string{"codex", "engine"})
	if err := leaser.Enqueue(t.Context(), sqlite.QueueTaskRecord{AdmissionKey: poolidentity.Key(), Run: poolidentity.Admission(), TaskID: task.ID, ProjectRoot: root, RawPayload: []byte(`{"required_engine":"engine"}`)}); err != nil {
		t.Fatal(err)
	}
	raw, err := b.call(coreproto.MethodWorkerLease, coreproto.WorkerLeaseParams{ProcessDrainVersion: 1, ProcessHost: nativeProcessRecoveryTestHost(t), RunContractVersion: daemonproto.RunContractVersion})
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &b.lease); err != nil {
		t.Fatal(err)
	}
	b.ref = executor.LeaseRef{Token: b.lease.LeaseToken, Generation: b.lease.LeaseGeneration}
	return b
}

func (b *rebindBusyBridge) call(method string, params any) (json.RawMessage, error) {
	raw, err := json.Marshal(params)
	if err != nil {
		return nil, err
	}
	return b.registry.HandleRequest(context.Background(), "rebind-busy-test", daemonproto.ComponentDaemon, method, raw)
}

func (b *rebindBusyBridge) inject(t *testing.T) {
	t.Helper()
	var writes, reads atomic.Int32
	b.trace.Reset(func(_ context.Context, query string) error {
		if strings.Contains(query, "lease_expires_at=lease_expires_at") && writes.Add(1) == 1 {
			return bridgeRenewalBusy{}
		}
		if sqlite.RenewalStatementKind(query) == "authority_read" && reads.Add(1) == 1 {
			return bridgeRenewalBusy{}
		}
		return nil
	})
}

// The server cannot learn the task before a rebind succeeds; the client's
// complete binding must survive that transient attempt.
func TestRebindTransientCorrelatesCompleteClientBinding(t *testing.T) {
	b := newRebindBusyBridge(t)
	b.inject(t)
	executionID := "cold-rebind-execution"
	_, err := b.call(coreproto.MethodWorkerRenew, coreproto.WorkerExecutionBinding{ExecutionID: executionID, Lease: &b.ref, Run: &b.lease.Run})
	if err == nil {
		t.Fatal("injected rebind contention manufactured renewal success")
	}
	client := executor.LeaseBinding{Run: b.lease.Run, ExecutionID: executionID, TaskID: b.taskID, Lease: b.ref}
	decoded := coreproto.DecodeRenewalError(executor.WithLeaseBinding(t.Context(), client), err)
	if errors.Is(decoded, executor.ErrLeaseLost) {
		t.Fatalf("rebind transient became unusable lease loss: %v", decoded)
	}
	var transient *executor.RenewalTransientError
	if !errors.As(decoded, &transient) {
		t.Fatalf("rebind transient was not classified: %v", decoded)
	}
	if !transient.RenewalTransientBinding().Equal(client) {
		t.Fatalf("rebind transient did not retain the client's complete binding: %+v", transient.Binding)
	}
}

// A cold rebind that carries no saved-run identity must still publish the
// execution and exact grant it was asked to renew.
func TestRebindTransientWithoutRunKeepsExecutionAndLease(t *testing.T) {
	b := newRebindBusyBridge(t)
	b.inject(t)
	executionID := "runless-rebind-execution"
	_, err := b.call(coreproto.MethodWorkerRenew, coreproto.WorkerExecutionBinding{ExecutionID: executionID, Lease: &b.ref})
	if err == nil {
		t.Fatal("injected rebind contention manufactured renewal success")
	}
	var protocol *transport.ProtocolError
	if !errors.As(err, &protocol) || protocol == nil || protocol.Code != coreproto.CodeRenewalTransient {
		t.Fatalf("runless rebind contention lost transient classification: %v", err)
	}
	if protocol.Details["execution_id"] != executionID {
		t.Fatalf("runless rebind transient omitted execution id: %v", protocol.Details)
	}
	lease, ok := protocol.Details["lease"].(executor.LeaseRef)
	if !ok || lease != b.ref {
		t.Fatalf("runless rebind transient omitted exact grant: %v", protocol.Details)
	}
}
