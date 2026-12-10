package worker

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"
	"wefthq.dev/weft/core/executor"
)

type captureProbe struct {
	declined chan executor.LeaseBinding
	run      executor.RunBinding
	renewed  chan executor.LeaseBinding
}

func (*captureProbe) LeaseTask(context.Context) (*executor.TaskLease, error) {
	return nil, executor.ErrNoTasks
}
func (p *captureProbe) DeclineLease(ctx context.Context, ref executor.LeaseRef) error {
	b, _ := executor.LeaseBindingFromContext(ctx)
	if b.Lease != ref {
		return errors.New("wrong decline reference")
	}
	p.declined <- b
	return nil
}
func (p *captureProbe) RenewLease(ctx context.Context, ref executor.LeaseRef) (LeaseRenewal, error) {
	b, _ := executor.LeaseBindingFromContext(ctx)
	p.renewed <- b
	now := time.Now().UTC()
	return LeaseRenewal{Lease: ref, ServerTime: now, ExpiresAt: now.Add(time.Minute)}, nil
}
func (p *captureProbe) ResolveRunBinding(context.Context, executor.LeaseBinding) (executor.RunBinding, error) {
	return p.run, nil
}

type captureReportProbe struct {
	wfMockBackend
	received executor.LeaseBinding
}

func (p *captureReportProbe) Progress(ctx context.Context, _ string, _ int, _ string) error {
	p.received, _ = executor.LeaseBindingFromContext(ctx)
	return nil
}

func TestRunCaptureRefusesBeforeAnyExecutionEffects(t *testing.T) {
	for _, arm := range []string{"zero", "mismatch"} {
		t.Run(arm, func(t *testing.T) {
			probe := &captureProbe{declined: make(chan executor.LeaseBinding, 2)}
			backend := new(wfMockBackend)
			provider := &wfMockProvisioner{rootDir: t.TempDir()}
			gates := new(wfMockGateRunner)
			var engines atomic.Int32
			loop := NewWorkerLoop(probe, backend, nil, func(string) (executor.RuntimeEngine, error) {
				engines.Add(1)
				return nil, errors.New("forbidden engine")
			}, provider, gates, WorkerIdentity{}, 1, time.Millisecond, time.Millisecond)
			lease := &executor.TaskLease{TaskID: "task", ExecutionID: "execution", LeaseToken: "grant", LeaseGeneration: "opaque", Run: fixtureRun("grant", "opaque")}
			if arm == "zero" {
				lease.Run = executor.RunBinding{}
			} else {
				lease.Run.Lease.Generation = "foreign"
			}
			var released atomic.Int32
			captured, handle, err := loop.captureExecution(t.Context(), lease, func() { released.Add(1) })
			var refusal *RunAdmissionError
			if captured != nil || handle != nil || !errors.As(err, &refusal) || !errors.Is(err, executor.ErrInvalidRunBinding) || released.Load() != 1 || len(loop.snapshotHandles()) != 0 {
				t.Fatalf("capture refusal published authority: lease=%v handle=%v error=%v release=%d", captured, handle, err, released.Load())
			}
			select {
			case binding := <-probe.declined:
				if binding.Lease != (executor.LeaseRef{Token: "grant", Generation: "opaque"}) || !binding.Run.Equal(executor.RunBinding{}) {
					t.Fatal("decline used untrusted run facts")
				}
			case <-time.After(time.Second):
				t.Fatal("exact grant was not declined")
			}
			if err := loop.runTask(t.Context(), lease); !errors.As(err, &refusal) {
				t.Fatalf("direct execution lost typed admission refusal: %v", err)
			}
			if engines.Load() != 0 || provider.provisioned != 0 || provider.cleanedUp != 0 || len(gates.calls) != 0 || len(backend.failCalls) != 0 || len(backend.completeCalls) != 0 || len(backend.escalateCalls) != 0 {
				t.Fatal("refusal entered execution or fallback effects")
			}
		})
	}
}
func TestRunCaptureRetainsIdentityAcrossRenewalAndDetachedReporting(t *testing.T) {
	run := fixtureRun("grant", "opaque")
	run.Attempt = 7
	probe := &captureProbe{run: run, renewed: make(chan executor.LeaseBinding, 4)}
	reporter := new(captureReportProbe)
	loop := NewWorkerLoop(probe, reporter, nil, nil, nil, nil, WorkerIdentity{}, 1, time.Millisecond, time.Millisecond)
	loop.runs.cadence = time.Minute
	lease, handle, err := loop.captureExecution(t.Context(), &executor.TaskLease{Run: run, TaskID: "task", ExecutionID: "execution", LeaseToken: "grant", LeaseGeneration: "opaque"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer loop.retireExecution(handle)
	lease.Run = executor.RunBinding{}
	if !handle.Binding().Run.Equal(run) {
		t.Fatal("capture did not retain immutable run")
	}
	if err = loop.startLeaseRenewal(handle, 0, true); err != nil {
		t.Fatal(err)
	}
	binding := <-probe.renewed
	if !binding.Run.Equal(run) {
		t.Fatal("bootstrap renewal changed run")
	}
	scoped := loop.executionLoop(handle)
	if err = scoped.reporter.Progress(context.WithoutCancel(handle.Context()), "grant", 50, "progress"); err != nil {
		t.Fatal(err)
	}
	if !reporter.received.Run.Equal(run) {
		t.Fatal("detached reporting changed run")
	}
}
func TestSavedGrantRefusalRetainsEvidenceAndCallsNoEngine(t *testing.T) {
	for _, arm := range []string{"missing", "zero", "mismatch"} {
		t.Run(arm, func(t *testing.T) {
			cp := validCheckpoint(t)
			store := newResumeMockCheckpointStore()
			store.add(cp)
			backend := new(wfMockBackend)
			var engines atomic.Int32
			var leaser TaskLeaser = benchmarkTaskLeaser{}
			if arm != "missing" {
				run := executor.RunBinding{}
				if arm == "mismatch" {
					run = fixtureRun("foreign", "1")
				}
				leaser = &captureProbe{run: run}
			}
			loop := NewWorkerLoop(leaser, backend, nil, func(string) (executor.RuntimeEngine, error) { engines.Add(1); return nil, nil }, nil, nil, WorkerIdentity{}, 1, time.Millisecond, time.Millisecond)
			loop.SetCheckpointStore(store)
			err := loop.processCheckpoint(t.Context(), &cp)
			var refusal *RunAdmissionError
			if !errors.As(err, &refusal) || store.count() != 1 || store.deleteCount != 0 || engines.Load() != 0 || len(backend.failCalls) != 0 || len(backend.completeCalls) != 0 || len(backend.escalateCalls) != 0 || len(loop.snapshotHandles()) != 0 {
				t.Fatalf("saved refusal had effects: error=%v engine=%d rows=%d", err, engines.Load(), store.count())
			}
		})
	}
}

type resolverOnlyFixture struct {
	TaskLeaser
	RunBindingResolver
}
type resolverRenewerFixture struct {
	TaskLeaser
	LeaseRenewer
	RunBindingResolver
}
type resolverDeclinerFixture struct {
	TaskLeaser
	LeaseDecliner
	RunBindingResolver
}
type resolverBothFixture struct {
	TaskLeaser
	LeaseRenewer
	LeaseDecliner
	RunBindingResolver
}

func TestRunBindingResolverForwardingPreservesOptionalAbsence(t *testing.T) {
	probe := &captureProbe{run: fixtureRun("grant", "opaque")}
	base := benchmarkTaskLeaser{}
	renewer := observedLeaseRenewer{base, probe, newLeaseRenewalObserver()}
	variants := []struct {
		name                    string
		leaser                  TaskLeaser
		renew, decline, resolve bool
	}{
		{"none", base, false, false, false},
		{"renew", renewer, true, false, false},
		{"decline", observedDecliningLeaser{base, probe}, false, true, false},
		{"renew-decline", observedDecliningRenewer{renewer, probe}, true, true, false},
		{"resolve", resolverOnlyFixture{base, probe}, false, false, true},
		{"resolve-renew", resolverRenewerFixture{base, probe, probe}, true, false, true},
		{"resolve-decline", resolverDeclinerFixture{base, probe, probe}, false, true, true},
		{"all", resolverBothFixture{base, probe, probe, probe}, true, true, true},
	}
	for _, variant := range variants {
		t.Run(variant.name, func(t *testing.T) {
			for _, candidate := range []TaskLeaser{variant.leaser, observeLeaseRenewals(variant.leaser, newLeaseRenewalObserver())} {
				_, renew := candidate.(LeaseRenewer)
				_, decline := candidate.(LeaseDecliner)
				resolver, resolve := candidate.(RunBindingResolver)
				if renew != variant.renew || decline != variant.decline || resolve != variant.resolve {
					t.Fatalf("optional capabilities changed for %T: renew=%t decline=%t resolve=%t", candidate, renew, decline, resolve)
				}
				if resolve {
					run, err := resolver.ResolveRunBinding(t.Context(), executor.LeaseBinding{Lease: probe.run.Lease})
					if err != nil || !run.Equal(probe.run) {
						t.Fatalf("resolver did not forward identity: run=%+v error=%v", run, err)
					}
				}
			}
		})
	}
}
