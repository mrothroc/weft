package worker

import (
	"context"
	"errors"
	"testing"
	"time"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
)

type lockPollingBackend struct {
	*lossLoopBackend
	declined chan executor.LeaseRef
	release  <-chan struct{}
}

func (*lockPollingBackend) Register(context.Context, WorkerIdentity) (RegisterResponse, error) {
	return RegisterResponse{Accepted: true, HeartbeatInterval: time.Second}, nil
}
func (*lockPollingBackend) Heartbeat(context.Context) (HeartbeatResponse, error) {
	return HeartbeatResponse{OK: true}, nil
}
func (*lockPollingBackend) RenewLease(_ context.Context, ref executor.LeaseRef) (LeaseRenewal, error) {
	now := time.Now()
	return LeaseRenewal{Lease: ref, ServerTime: now, ExpiresAt: now.Add(30 * time.Second)}, nil
}
func (b *lockPollingBackend) DeclineLease(_ context.Context, ref executor.LeaseRef) error {
	b.declined <- ref
	<-b.release
	return nil
}

type firstAdmissionRefused struct{}

func (firstAdmissionRefused) LockTask(_ context.Context, id, _ string) error {
	if id == "task-a" {
		return errors.New("completion lock conflict")
	}
	return nil
}
func (firstAdmissionRefused) UnlockTask(context.Context, string, string) error { return nil }

type pollingPositiveEngine struct{ healthy chan struct{} }

func (e pollingPositiveEngine) Execute(_ context.Context, lease executor.TaskLease, _ *executor.Workspace) (gate.StageOutput, error) {
	if lease.TaskID != "task-b" {
		return gate.StageOutput{}, errors.New("refused admission reached engine")
	}
	close(e.healthy)
	return gate.StageOutput{Data: "healthy"}, nil
}

func TestCompletionLockRefusalPollsWhileDeclineBlocked(t *testing.T) {
	release := make(chan struct{})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	backend := &lockPollingBackend{lossLoopBackend: &lossLoopBackend{leases: []*executor.TaskLease{
		{Run: fixtureRun("row-a", "1"), TaskID: "task-a", ExecutionID: "run-a", LeaseToken: "row-a", LeaseGeneration: "1", LeaseTimeout: 30 * time.Second, RequiredEngine: "engine"},
		{Run: fixtureRun("row-b", "1"), TaskID: "task-b", ExecutionID: "run-b", LeaseToken: "row-b", LeaseGeneration: "1", LeaseTimeout: 30 * time.Second, RequiredEngine: "engine"},
	}, finished: make(chan struct{})}, declined: make(chan executor.LeaseRef, 1), release: release}
	healthy := make(chan struct{})
	loop := NewWorkerLoop(backend, backend, backend, func(string) (executor.RuntimeEngine, error) { return pollingPositiveEngine{healthy}, nil }, &wfMockProvisioner{rootDir: t.TempDir()}, &wfMockGateRunner{fn: func(context.Context, []string, gate.StageOutput) (*gate.RunResult, error) {
		return &gate.RunResult{Accepted: true}, nil
	}}, WorkerIdentity{}, 1, time.Millisecond, time.Millisecond)
	loop.SetTaskLocker(firstAdmissionRefused{})
	done := make(chan error, 1)
	go func() { done <- loop.Run(ctx) }()
	defer func() {
		close(release)
		cancel()
		select {
		case err := <-done:
			if err != nil {
				t.Error(err)
			}
		case <-time.After(6 * time.Second):
			t.Error("lock refusal worker failed to drain")
		}
	}()
	select {
	case ref := <-backend.declined:
		if ref.Token != "row-a" || ref.Generation != "1" {
			t.Fatal("decline targeted another grant")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("completion-lock refusal did not decline exact grant")
	}
	select {
	case <-healthy:
	case <-time.After(3 * time.Second):
		t.Fatal("blocked decline held slot or stopped polling")
	}
}
