package worker

import (
	"context"
	"errors"
	"testing"
	"time"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/daemonproto"
)

type refusedAdmissionLocker struct{ unlocks int }

func (*refusedAdmissionLocker) LockTask(context.Context, string, string) error {
	return errors.New("completion lock refused")
}
func (l *refusedAdmissionLocker) UnlockTask(context.Context, string, string) error {
	l.unlocks++
	return nil
}

type admissionReporter struct {
	*resumeMockBackend
	acks, progress int
}

func (r *admissionReporter) AckTask(context.Context, string) error { r.acks++; return nil }
func (r *admissionReporter) Progress(context.Context, string, int, string) error {
	r.progress++
	return nil
}

func TestRunOncePoolProjectsBoundAdmissionPorts(t *testing.T) {
	reporter := &admissionReporter{resumeMockBackend: &resumeMockBackend{}}
	locker := &refusedAdmissionLocker{}
	identity := WorkerIdentity{Labels: map[string]string{
		daemonproto.WorkerAdmissionContractLabel: daemonproto.WorkerAdmissionBoundLockAck,
	}}
	loop := NewWorkerLoop(nil, reporter, nil, nil, nil, nil, identity, 1, 0, 0)
	loop.SetTaskLocker(locker)
	runner := loop.runOnceExecutor()
	if runner.config.Locker != locker || runner.config.Reporter != reporter {
		t.Fatal("pool runner did not capture the bound locker and Ack reporter")
	}
}
func TestCompletionLockRefusalNeverAdmitsWork(t *testing.T) {
	r := &admissionReporter{resumeMockBackend: &resumeMockBackend{}}
	calls := 0
	loop := newTestWorkerLoop(nil, r, nil, func(string) (executor.RuntimeEngine, error) { calls++; return nil, errors.New("engine must not run") }, nil, nil, WorkerIdentity{WorkerID: "worker"}, 1, time.Second, time.Second)
	locker := &refusedAdmissionLocker{}
	loop.SetTaskLocker(locker)
	err := loop.runTask(context.Background(), &executor.TaskLease{Run: fixtureRun("row", "1"), TaskID: "task", LeaseToken: "row", LeaseGeneration: "1", LeaseTimeout: time.Minute, RequiredEngine: "engine"})
	var loss *executor.LeaseLostError
	if !errors.As(err, &loss) || loss.Loss.Reason != executor.LeaseLossCancelled {
		t.Fatalf("completion-lock refusal did not cancel admission: %v", err)
	}
	if calls != 0 || r.acks != 0 || r.progress != 0 || len(r.failCalls) != 0 || len(r.escalateCalls) != 0 || locker.unlocks != 0 {
		t.Fatalf("completion-lock refusal admitted effects: engines=%d ack=%d progress=%d fail=%d escalate=%d unlock=%d", calls, r.acks, r.progress, len(r.failCalls), len(r.escalateCalls), locker.unlocks)
	}
}
