//go:build unix

package worker

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
)

type entryFenceProvider struct {
	poolEffectBackend
	calls atomic.Int32
	deny  atomic.Bool
	mode  string
	reply chan executor.LeaseRef
	allow chan struct{}
}

func TestManagedEntryRawRenewalFailureIsLeaseLoss(t *testing.T) {
	f := newTrustWorkspace(t, false)
	ref := executor.ProvisionOptsFromLease(*f.lease).Lease
	h := newLeaseHandle(t.Context(), executor.LeaseBinding{Run: f.lease.Run, ExecutionID: "fixture", TaskID: f.lease.TaskID, Lease: ref}, nil, nil)
	defer h.Retire()
	ws, err := f.provider.Provision(h.Context(), executor.ProvisionOptsFromLease(*f.lease))
	if err != nil {
		t.Fatal(err)
	}
	before := entryFenceRecord(t, ws)
	failed := errors.New("renewal did not return a confirmation")
	ctx := executor.WithManagedEntryCheck(h.Context(), func(ctx context.Context) error {
		return h.finishManagedEntry(ctx, false, failed)
	})
	engine := &trustEngine{}
	source := &poolEffectBackend{}
	finalizer := executor.NewRunFinalizer(ctx, executor.RunFinalizerConfig{Lease: *f.lease, Source: source, Admission: h, Provisioner: f.provider})
	finalizer.SetWorkspace(ws)
	_, err = executor.ExecuteObserved(ctx, ctx, engine, *f.lease, ws, executor.ExternalEffectInvocation{Required: true})
	err = finalizer.FinishRun(ctx, err)
	var loss *executor.LeaseLostError
	var recovery *executor.ExternalEffectRecoveryError
	trace := source.trace.snapshot()
	if !errors.As(err, &loss) || loss.Loss.Reason != executor.LeaseLossRenewalUnavailable || !errors.Is(err, failed) ||
		errors.As(err, &recovery) || len(trace) != 0 || engine.calls != 0 {
		t.Errorf("raw renewal error escaped lease loss: reports=%v invocations=%d err=%v", trace, engine.calls, err)
	}
	if after := entryFenceRecord(t, ws); after != before {
		t.Fatalf("raw renewal failure changed evidence: before=%+v after=%+v", before, after)
	}
}

func (p *entryFenceProvider) RenewLease(ctx context.Context, ref executor.LeaseRef) (LeaseRenewal, error) {
	b, ok := executor.LeaseBindingFromContext(ctx)
	if !ok || b.Lease != ref || b.Run.Lease != ref {
		return LeaseRenewal{}, errors.New("missing exact grant")
	}
	call := p.calls.Add(1)
	if p.deny.Load() {
		switch p.mode {
		case "unconfirmed":
			return LeaseRenewal{Lease: ref}, nil
		case "transient":
			return LeaseRenewal{}, &executor.RenewalTransientError{Binding: b, Category: "store_busy", Phase: "renewal_update", Err: errors.New("busy")}
		default:
			return LeaseRenewal{}, &executor.LeaseLostError{Loss: executor.LeaseLoss{TaskID: b.TaskID, ExecutionID: b.ExecutionID, Lease: ref, Reason: executor.LeaseLossOwnerMismatch}}
		}
	}
	if p.reply != nil && call == 2 {
		p.reply <- ref
		select {
		case <-p.allow:
		case <-ctx.Done():
			return LeaseRenewal{}, ctx.Err()
		}
	}
	return p.poolEffectBackend.RenewLease(ctx, ref)
}

type entryFenceWorkspace struct {
	executor.LeaseWorkspaceProvisioner
	allocated chan *executor.Workspace
	cleanups  *atomic.Int32
}

func (p entryFenceWorkspace) ScopeManagedLease(ref executor.LeaseRef, cadence time.Duration, at time.Time) (executor.LeaseWorkspaceProvisioner, error) {
	scoped, err := p.LeaseWorkspaceProvisioner.ScopeManagedLease(ref, cadence, at)
	p.LeaseWorkspaceProvisioner = scoped
	return p, err
}

func (p entryFenceWorkspace) Provision(ctx context.Context, opts executor.ProvisionOpts) (*executor.Workspace, error) {
	ws, err := p.LeaseWorkspaceProvisioner.Provision(ctx, opts)
	if err == nil {
		p.allocated <- ws
	}
	return ws, err
}

func (p entryFenceWorkspace) Cleanup(ctx context.Context, ws *executor.Workspace) error {
	p.cleanups.Add(1)
	return p.LeaseWorkspaceProvisioner.Cleanup(ctx, ws)
}

type entryFenceRun struct {
	err     error
	receipt executor.TerminalReceipt
}

func startEntryFenceRun(ctx context.Context, t *testing.T, f *trustWorkspace, provider *entryFenceProvider, engine executor.RuntimeEngine) (*executor.Workspace, *LeaseHandle, *atomic.Int32, <-chan entryFenceRun) {
	t.Helper()
	provisioner := entryFenceWorkspace{LeaseWorkspaceProvisioner: f.provider, allocated: make(chan *executor.Workspace, 1), cleanups: new(atomic.Int32)}
	f.lease.LeaseTimeout = 5 * time.Minute
	factory := func(string) (executor.RuntimeEngine, error) { return engine, nil }
	gates := approvingGates()
	var handle *LeaseHandle
	runner := NewRunOnceExecutor(RunOnceConfig{
		Workflow: NewWorkflowRunner(provider, factory, provisioner, gates), Reporter: provider,
		Provisioner: provisioner, EngineFactory: factory, Gates: gates,
		renewalPump: func(h *LeaseHandle, pump *renewalEventPump) {
			if pump != nil {
				handle = h
			}
		},
	})
	done := make(chan entryFenceRun, 1)
	go func() {
		observation, err := runner.RunOnce(ctx, RunInput{Lease: *f.lease, Authority: provider, RenewalCadence: 30 * time.Second, NextSequence: 1})
		done <- entryFenceRun{err, observation.Terminal}
	}()
	select {
	case ws := <-provisioner.allocated:
		return ws, handle, provisioner.cleanups, done
	case result := <-done:
		t.Fatalf("run ended before workspace allocation: %v", result.err)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	return nil, nil, nil, nil
}

func entryFenceRecord(t *testing.T, ws *executor.Workspace) executor.ExternalEffectRecord {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(filepath.Dir(ws.RootDir), "record.json"))
	if err != nil {
		t.Fatal(err)
	}
	var record struct {
		Effect *executor.ExternalEffectRecord `json:"external_effect"`
	}
	if err := json.Unmarshal(raw, &record); err != nil || record.Effect == nil {
		t.Fatalf("read effect record: %v", err)
	}
	return *record.Effect
}

func openEntryFenceLock(t *testing.T, ws *executor.Workspace) *os.File {
	t.Helper()
	file, err := os.OpenFile(filepath.Join(ws.ManagedIdentity.RepositoryCommonDir, "weft-record-"+ws.ID+".lock"), os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = file.Close() })
	return file
}

func pauseEntryBaseline(t *testing.T, f *trustWorkspace, advertisement string) (string, string) {
	t.Helper()
	remote := filepath.Join(t.TempDir(), "remote.git")
	trustGit(t, f.repo, "init", "--bare", "-q", remote)
	trustGit(t, f.repo, "remote", "add", "origin", remote)
	git, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	count, paused, proceed := filepath.Join(dir, "count"), filepath.Join(dir, "paused"), filepath.Join(dir, "proceed")
	t.Setenv("ENTRY_GIT", git)
	t.Setenv("ENTRY_ADVERTISEMENT", advertisement)
	t.Setenv("ENTRY_COUNT", count)
	t.Setenv("ENTRY_PAUSED", paused)
	t.Setenv("ENTRY_PROCEED", proceed)
	script := `#!/bin/sh
if [ "$3" = ls-remote ] && [ "$4" = --refs ]; then
  n=0
  if [ -f "$ENTRY_COUNT" ]; then read -r n < "$ENTRY_COUNT"; fi
  n=$((n+1))
  printf '%s\n' "$n" > "$ENTRY_COUNT"
  if [ "$n" = "$ENTRY_ADVERTISEMENT" ]; then
    : > "$ENTRY_PAUSED"
    while [ ! -f "$ENTRY_PROCEED" ]; do sleep 0.01; done
  fi
fi
exec "$ENTRY_GIT" "$@"
`
	if err := os.WriteFile(filepath.Join(dir, "git"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	return paused, proceed
}

func TestManagedEntryFenceRefusesBeforePending(t *testing.T) {
	for _, mode := range []string{"flat", "workflow", "retry", "unconfirmed", "transient"} {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 25*time.Second)
			defer cancel()
			f := newTrustWorkspace(t, false)
			if mode != "workflow" {
				f.lease.Workflow = nil
			}
			advertisement, allowed := "1", int32(0)
			if mode == "retry" {
				advertisement, allowed = "3", 1
			}
			paused, proceed := pauseEntryBaseline(t, f, advertisement)
			provider := &entryFenceProvider{mode: mode}
			var invocations atomic.Int32
			engine := workerRuntimeEngineFunc(func(context.Context, executor.TaskLease, *executor.Workspace) (gate.StageOutput, error) {
				if invocations.Add(1) == 1 && mode == "retry" {
					return gate.StageOutput{}, errors.New("HTTP 429")
				}
				return gate.StageOutput{}, nil
			})
			ws, handle, cleanups, done := startEntryFenceRun(ctx, t, f, provider, engine)
			ticker := time.NewTicker(10 * time.Millisecond)
			defer ticker.Stop()
			for {
				if _, err := os.Stat(paused); err == nil {
					break
				} else if !os.IsNotExist(err) {
					t.Fatal(err)
				}
				select {
				case result := <-done:
					t.Fatalf("run ended before entry barrier: %v", result.err)
				case <-ticker.C:
				case <-ctx.Done():
					t.Fatal("entry barrier was not reached")
				}
			}
			lock := openEntryFenceLock(t, ws)
			if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
				t.Fatal(err)
			}
			before := entryFenceRecord(t, ws)
			// Retire or withhold confirmation at the provider only. Nothing has
			// notified the worker of a lost grant when it resumes the baseline.
			provider.deny.Store(true)
			if mode == "transient" {
				if err := signalRunLeaseRenewal(handle, nil); err != nil || !handle.Active() {
					t.Fatalf("exhausted heartbeat retries revoked still-current local authority: %v", err)
				}
				if provider.calls.Load() != 5 {
					t.Fatalf("heartbeat did not exhaust its bounded attempts: %d calls", provider.calls.Load())
				}
			}
			if err := os.WriteFile(proceed, nil, 0600); err != nil {
				t.Fatal(err)
			}
			if err := lock.Close(); err != nil {
				t.Fatal(err)
			}
			select {
			case result := <-done:
				want := executor.LeaseLossOwnerMismatch
				if mode == "unconfirmed" || mode == "transient" {
					want = executor.LeaseLossRenewalUnavailable
				}
				var loss *executor.LeaseLostError
				var recovery *executor.ExternalEffectRecoveryError
				trace := provider.trace.snapshot()
				if !errors.As(result.err, &loss) || loss.Loss.Reason != want || loss.Loss.Lease != f.lease.Run.Lease || errors.As(result.err, &recovery) ||
					invocations.Load() != allowed || cleanups.Load() != 0 || result.receipt.Confirmed ||
					slices.Contains(trace, "complete") || slices.Contains(trace, "fail") || slices.Contains(trace, "escalate") {
					t.Fatalf("entry crossed without fresh confirmation: calls=%d cleanups=%d renewals=%d trace=%v err=%v", invocations.Load(), cleanups.Load(), provider.calls.Load(), trace, result.err)
				}
				if after := entryFenceRecord(t, ws); after != before {
					t.Fatalf("refusal changed managed evidence: before=%+v after=%+v", before, after)
				}
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
		})
	}
}

func TestManagedEntryFenceHoldsRecordLockThroughPending(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	f := newTrustWorkspace(t, false)
	f.lease.Workflow = nil
	pauseEntryBaseline(t, f, "0")
	provider := &entryFenceProvider{reply: make(chan executor.LeaseRef, 1), allow: make(chan struct{})}
	invoked, finish := make(chan struct{}), make(chan struct{})
	engine := workerRuntimeEngineFunc(func(ctx context.Context, _ executor.TaskLease, _ *executor.Workspace) (gate.StageOutput, error) {
		close(invoked)
		select {
		case <-finish:
		case <-ctx.Done():
		}
		return gate.StageOutput{}, nil
	})
	ws, handle, _, done := startEntryFenceRun(ctx, t, f, provider, engine)
	select {
	case <-invoked:
		t.Fatal("engine entered without a fresh renewal under the record lock")
	case ref := <-provider.reply:
		if ref != f.lease.Run.Lease {
			t.Fatal("renewal used a different grant")
		}
	case <-ctx.Done():
		t.Fatal("no entry renewal")
	}
	lock := openEntryFenceLock(t, ws)
	assertLockedUnstarted := func() {
		t.Helper()
		if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); !errors.Is(err, syscall.EWOULDBLOCK) {
			t.Fatalf("record lock is available during entry renewal: %v", err)
		}
		if got := entryFenceRecord(t, ws); got.Status != "unstarted" {
			t.Fatalf("changed record before the pending commit: %+v", got)
		}
	}
	assertLockedUnstarted()
	accepted, commit := make(chan struct{}), make(chan struct{})
	controller := handle.renewal
	controller.mu.Lock()
	schedule := controller.schedule
	controller.schedule = func(delay time.Duration, callback func()) renewalTimer {
		// The controller has validated the reply and advanced the deadline.
		close(accepted)
		select {
		case <-commit:
		case <-ctx.Done():
		}
		return schedule(delay, callback)
	}
	controller.mu.Unlock()
	close(provider.allow)
	select {
	case <-accepted:
		assertLockedUnstarted()
	case <-ctx.Done():
		t.Fatal("entry renewal was not accepted")
	}
	close(commit)
	ticker := time.NewTicker(5 * time.Millisecond)
	defer ticker.Stop()
	for {
		err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			break
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) {
			t.Fatal(err)
		}
		select {
		case <-ticker.C:
		case <-ctx.Done():
			t.Fatal("record lock was not released")
		}
	}
	if got := entryFenceRecord(t, ws); got.Status != "pending" {
		t.Fatalf("writer released the record lock before pending: %+v", got)
	}
	if err := lock.Close(); err != nil {
		t.Fatal(err)
	}
	close(finish)
	select {
	case <-done:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
}
