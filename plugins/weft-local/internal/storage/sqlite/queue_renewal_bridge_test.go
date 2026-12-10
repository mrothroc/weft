package sqlite_test

import (
	"encoding/json"
	"testing"

	"wefthq.dev/weft/core/executor"
	coreproto "wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/internal/daemon/daemonproto"
	weftlocal "wefthq.dev/weft/plugins/weft-local"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/service"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
	"wefthq.dev/weft/plugins/weft-local/internal/testutil/poolidentity"
	"wefthq.dev/weft/plugins/weft-local/pluginserver"
)

func TestKnownGrantBridgeRenewalStatementCount(t *testing.T) {
	root := t.TempDir()
	store, trace := sqlite.NewRenewalTraceStoreForTest(t, root)
	plugin, err := weftlocal.New("", weftlocal.WithStore(store), weftlocal.WithProjectRoot(root))
	if err != nil {
		t.Fatal(err)
	}
	registry := pluginserver.NewRegistry()
	pluginserver.RegisterDaemonWorkerHandlers(registry, plugin)
	call := func(method string, params any) json.RawMessage {
		t.Helper()
		raw, err := json.Marshal(params)
		if err != nil {
			t.Fatal(err)
		}
		out, err := registry.HandleRequest(t.Context(), "renewal-test", daemonproto.ComponentDaemon, method, raw)
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	call(daemonproto.MethodWorkerRegister, daemonproto.WorkerRegisterParams{Identity: worker.WorkerIdentity{Engines: []string{"codex", "engine"}, WorkerID: "holder", Labels: map[string]string{worker.ProjectRootLabel: root}}})
	project, err := service.NewProjectService(store).Create(t.Context(), model.CreateProject{Name: "renewal round trip"})
	if err != nil {
		t.Fatal(err)
	}
	task, err := service.NewTaskService(service.DepsFromFullStore(store)).Create(t.Context(), model.CreateTask{ProjectID: project.ID, Title: "renewal", Status: "todo"})
	if err != nil {
		t.Fatal(err)
	}
	leaser := sqlite.NewSQLiteTaskLeaserWithProjectRoot(store.DB(), "holder", root, []string{"codex", "engine"})
	if err := leaser.Enqueue(t.Context(), sqlite.QueueTaskRecord{AdmissionKey: poolidentity.Key(), Run: poolidentity.Admission(), TaskID: task.ID, ProjectRoot: root, RawPayload: []byte(`{"required_engine":"engine"}`)}); err != nil {
		t.Fatal(err)
	}
	var lease coreproto.WorkerLeaseResult
	if err := json.Unmarshal(call(coreproto.MethodWorkerLease, coreproto.WorkerLeaseParams{ProcessDrainVersion: 1, ProcessHost: nativeProcessRecoveryTestHost(t), RunContractVersion: daemonproto.RunContractVersion}), &lease); err != nil {
		t.Fatal(err)
	}
	ref := executor.LeaseRef{Token: lease.LeaseToken, Generation: lease.LeaseGeneration}
	trace.Reset(nil)
	call(coreproto.MethodWorkerRenew, coreproto.WorkerExecutionBinding{ExecutionID: lease.ExecutionID, Lease: &ref, Run: &lease.Run})
	statements := trace.Statements()
	expected := []string{"authority_read", "task_owner_read", "begin", "writer_reservation", "renewal_update", "commit"}
	if len(statements) != len(expected) {
		t.Fatalf("known-grant bridge needs exactly authority SELECT + owner SELECT + serialized renewal transaction; statements=%v", statements)
	}
	for i, kind := range expected {
		if got := sqlite.RenewalStatementKind(statements[i]); got != kind {
			t.Fatalf("statement %d: kind=%s want=%s SQL=%s", i, got, kind, statements[i])
		}
	}
}
