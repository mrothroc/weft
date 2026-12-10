package sqlite_test

import (
	"context"
	"encoding/json"
	"errors"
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

type bridgeRenewalBusy struct{}

func (bridgeRenewalBusy) Error() string { return "private SQL busy detail" }
func (bridgeRenewalBusy) Code() int     { return 5 | 2<<8 }

func TestBridgeRenewalStoreFaultIsTransientNotLeaseLost(t *testing.T) {
	for _, phase := range []string{"renewal_update", "authority_read"} {
		for _, fault := range []struct {
			name  string
			cause error
		}{{"deadline", context.DeadlineExceeded}, {"sqlite_busy", bridgeRenewalBusy{}}} {
			t.Run(phase+"/"+fault.name, func(t *testing.T) {
				root := t.TempDir()
				store, trace := sqlite.NewRenewalTraceStoreForTest(t, root)
				plugin, err := weftlocal.New("", weftlocal.WithStore(store), weftlocal.WithProjectRoot(root))
				if err != nil {
					t.Fatal(err)
				}
				registry := pluginserver.NewRegistry()
				pluginserver.RegisterDaemonWorkerHandlers(registry, plugin)
				call := func(method string, params any) (json.RawMessage, error) {
					raw, err := json.Marshal(params)
					if err != nil {
						return nil, err
					}
					return registry.HandleRequest(t.Context(), "renewal-fault-test", daemonproto.ComponentDaemon, method, raw)
				}
				if _, err := call(daemonproto.MethodWorkerRegister, daemonproto.WorkerRegisterParams{Identity: worker.WorkerIdentity{Engines: []string{"codex", "engine"}, WorkerID: "holder", Labels: map[string]string{worker.ProjectRootLabel: root}}}); err != nil {
					t.Fatal(err)
				}
				project, err := service.NewProjectService(store).Create(t.Context(), model.CreateProject{Name: "renewal fault"})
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
				raw, err := call(coreproto.MethodWorkerLease, coreproto.WorkerLeaseParams{ProcessDrainVersion: 1, ProcessHost: nativeProcessRecoveryTestHost(t), RunContractVersion: daemonproto.RunContractVersion})
				if err != nil {
					t.Fatal(err)
				}
				var lease coreproto.WorkerLeaseResult
				if err := json.Unmarshal(raw, &lease); err != nil {
					t.Fatal(err)
				}
				ref := executor.LeaseRef{Token: lease.LeaseToken, Generation: lease.LeaseGeneration}
				binding := coreproto.WorkerExecutionBinding{ExecutionID: lease.ExecutionID, Lease: &ref, Run: &lease.Run}
				if _, err := call(coreproto.MethodWorkerRenew, binding); err != nil {
					t.Fatal(err)
				}
				var injections atomic.Int32
				trace.Reset(func(_ context.Context, query string) error {
					if sqlite.RenewalStatementKind(query) == phase && injections.Add(1) == 1 {
						return fault.cause
					}
					return nil
				})
				_, err = call(coreproto.MethodWorkerRenew, binding)
				var wire *transport.ProtocolError
				if !errors.As(err, &wire) {
					t.Fatalf("injected bridge fault lost its protocol classification: %v", err)
				}
				// Private causes do not survive stdio; serialize the protocol envelope.
				encoded, encodeErr := json.Marshal(wire)
				if encodeErr != nil {
					t.Fatal(encodeErr)
				}
				var decoded transport.ProtocolError
				if err := json.Unmarshal(encoded, &decoded); err != nil {
					t.Fatal(err)
				}
				if decoded.Code != "RENEWAL_TRANSIENT" {
					t.Errorf("bridge %s transient fault encoded %s instead of RENEWAL_TRANSIENT", phase, decoded.Code)
				}
				if decoded.Code == coreproto.CodeLeaseLost {
					t.Errorf("bridge %s transient fault fabricated LEASE_LOST while TTL remained", phase)
				}
				if _, err := call(coreproto.MethodWorkerRenew, binding); err != nil {
					t.Fatalf("same confirmed grant did not recover on next attempt: %v", err)
				}
				if _, err := store.DB().ExecContext(t.Context(), "DELETE FROM task_queue WHERE id=?", ref.Token); err != nil {
					t.Fatal(err)
				}
				_, err = call(coreproto.MethodWorkerRenew, binding)
				if !errors.As(err, &wire) || wire.Code != coreproto.CodeLeaseLost || wire.Details["reason"] != executor.LeaseLossNotFound {
					t.Errorf("actual authority disappearance did not yield definite not_found: %v", err)
				}
			})
		}
	}
}
