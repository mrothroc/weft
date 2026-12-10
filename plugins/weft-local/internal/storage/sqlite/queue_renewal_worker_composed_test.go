//go:build unix

package sqlite_test

import (
	"context"
	"encoding/json"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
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

type composedRenewalAuthority struct {
	registry  *pluginserver.Registry
	attempts  atomic.Int32
	confirmed chan int32
}

func (*composedRenewalAuthority) LeaseTask(context.Context) (*executor.TaskLease, error) {
	return nil, executor.ErrNoTasks
}
func (a *composedRenewalAuthority) RenewLease(ctx context.Context, ref executor.LeaseRef) (worker.LeaseRenewal, error) {
	ordinal := a.attempts.Add(1)
	raw, err := json.Marshal(coreproto.BindingFromContext(ctx))
	if err != nil {
		return worker.LeaseRenewal{}, err
	}
	out, err := a.registry.HandleRequest(ctx, "renewal-composed", daemonproto.ComponentDaemon, coreproto.MethodWorkerRenew, raw)
	if err != nil {
		var protocol *transport.ProtocolError
		if errors.As(err, &protocol) {
			// The actual production decoder sees only wire facts, not private driver
			// causes retained by in-process wrappers.
			data, encodeErr := json.Marshal(protocol)
			if encodeErr != nil {
				return worker.LeaseRenewal{}, encodeErr
			}
			var wire transport.ProtocolError
			if decodeErr := json.Unmarshal(data, &wire); decodeErr != nil {
				return worker.LeaseRenewal{}, decodeErr
			}
			err = &wire
		}
		return worker.LeaseRenewal{}, coreproto.DecodeRenewalError(ctx, err)
	}
	var ack worker.LeaseRenewal
	if err := json.Unmarshal(out, &ack); err != nil {
		return ack, err
	}
	if ack.Lease != ref {
		return ack, errors.New("composed renewal changed grant")
	}
	a.confirmed <- ordinal
	return ack, nil
}

type composedRenewalReporter struct{ reports atomic.Int32 }

func (*composedRenewalReporter) AckTask(context.Context, string) error               { return nil }
func (*composedRenewalReporter) Progress(context.Context, string, int, string) error { return nil }
func (r *composedRenewalReporter) Complete(context.Context, string, executor.RunResult) error {
	r.reports.Add(1)
	return nil
}
func (r *composedRenewalReporter) Fail(context.Context, string, string) error {
	r.reports.Add(1)
	return nil
}
func (r *composedRenewalReporter) Escalate(context.Context, string, executor.EscalationEvent) error {
	r.reports.Add(1)
	return nil
}

type composedRenewalProvisioner struct {
	root    string
	cleaned atomic.Bool
}

func (p *composedRenewalProvisioner) Provision(context.Context, executor.ProvisionOpts) (*executor.Workspace, error) {
	return &executor.Workspace{RootDir: p.root}, nil
}
func (p *composedRenewalProvisioner) Cleanup(context.Context, *executor.Workspace) error {
	p.cleaned.Store(true)
	return nil
}

type composedRenewalEngine struct{ entered chan struct{} }

func (e composedRenewalEngine) Execute(ctx context.Context, _ executor.TaskLease, _ *executor.Workspace) (gate.StageOutput, error) {
	close(e.entered)
	<-ctx.Done()
	return gate.StageOutput{}, ctx.Err()
}

func TestRealDriverTransientRenewalRetriesThenLosesAuthority(t *testing.T) {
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
				call := func(method string, params any) json.RawMessage {
					t.Helper()
					raw, err := json.Marshal(params)
					if err != nil {
						t.Fatal(err)
					}
					out, err := registry.HandleRequest(t.Context(), "composed-fixture", daemonproto.ComponentDaemon, method, raw)
					if err != nil {
						t.Fatal(err)
					}
					return out
				}
				call(daemonproto.MethodWorkerRegister, daemonproto.WorkerRegisterParams{Identity: worker.WorkerIdentity{Engines: []string{"codex", "engine"}, WorkerID: "holder", Labels: map[string]string{worker.ProjectRootLabel: root}}})
				project, err := service.NewProjectService(store).Create(t.Context(), model.CreateProject{Name: "composed renewal"})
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
				authority := &composedRenewalAuthority{registry: registry, confirmed: make(chan int32, 16)}
				reporter := &composedRenewalReporter{}
				provisioner := &composedRenewalProvisioner{root: t.TempDir()}
				engine := composedRenewalEngine{entered: make(chan struct{})}
				runner := worker.NewRunOnceExecutor(worker.RunOnceConfig{Reporter: reporter, Provisioner: provisioner, EngineFactory: func(string) (executor.RuntimeEngine, error) { return engine, nil }})
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				done := make(chan error, 1)
				go func() {
					_, err := runner.RunOnce(ctx, worker.RunInput{Lease: lease.ToTaskLease(), Authority: authority, RenewalCadence: 200 * time.Millisecond, NextSequence: 1, ResultExpectation: "observational"})
					done <- err
				}()
				select {
				case <-engine.entered:
				case err := <-done:
					t.Fatalf("run refused before fixture engine: %v", err)
				case <-time.After(3 * time.Second):
					t.Fatal("run failed to enter engine")
				}
				<-authority.confirmed // The bootstrap confirmation is already consumed by admission.
				var injected atomic.Bool
				var failedOrdinal atomic.Int32
				trace.Reset(func(_ context.Context, query string) error {
					if sqlite.RenewalStatementKind(query) == phase && injected.CompareAndSwap(false, true) {
						failedOrdinal.Store(authority.attempts.Load())
						return fault.cause
					}
					return nil
				})
				var recoveredOrdinal int32
				timeout := time.After(3 * time.Second)
				waiting := true
				for waiting {
					select {
					case ordinal := <-authority.confirmed:
						if failed := failedOrdinal.Load(); failed > 0 && ordinal > failed {
							recoveredOrdinal = ordinal
							waiting = false
						}
					case err := <-done:
						t.Fatalf("transient real-driver %s ended worker before retry: %v", phase, err)
					case <-timeout:
						t.Fatal("transient renewal was not retried")
					}
				}
				if !injected.Load() || recoveredOrdinal != failedOrdinal.Load()+1 {
					t.Fatalf("real-driver fault skipped automatic retry: injected=%v failed=%d recovered=%d", injected.Load(), failedOrdinal.Load(), recoveredOrdinal)
				}
				ref := executor.LeaseRef{Token: lease.LeaseToken, Generation: lease.LeaseGeneration}
				if _, err := store.DB().ExecContext(t.Context(), "DELETE FROM task_queue WHERE id=?", ref.Token); err != nil {
					t.Fatal(err)
				}
				select {
				case err := <-done:
					var loss *executor.LeaseLostError
					if !errors.As(err, &loss) || loss.Loss.Reason != executor.LeaseLossNotFound {
						t.Fatalf("actual lost authority did not cancel with not_found: %v", err)
					}
				case <-time.After(3 * time.Second):
					t.Fatal("worker continued after actual authority loss")
				}
				calls := authority.attempts.Load()
				if reporter.reports.Load() != 0 || provisioner.cleaned.Load() {
					t.Fatal("loser submitted fallback outcome or cleaned recovery material")
				}
				if calls != recoveredOrdinal+1 {
					t.Errorf("unexpected retry after authority disappeared: calls=%d recovered=%d", calls, recoveredOrdinal)
				}
			})
		}
	}
}
