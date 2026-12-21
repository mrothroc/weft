package worker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"testing"
	"time"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
	"wefthq.dev/weft/core/process"
)

type leaseCarriageProvisioner struct {
	wfMockProvisioner
	opts executor.ProvisionOpts
}

func (p *leaseCarriageProvisioner) Provision(ctx context.Context, opts executor.ProvisionOpts) (*executor.Workspace, error) {
	p.opts = opts
	return p.wfMockProvisioner.Provision(ctx, opts)
}
func TestWorkflowLeaseCarriage(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	p := &leaseCarriageProvisioner{}
	backend := &wfMockBackend{}
	runner := NewWorkflowRunner(backend, func(string) (executor.RuntimeEngine, error) { return &wfMockEngine{}, nil }, p, &wfMockGateRunner{fn: func(_ context.Context, names []string, _ gate.StageOutput) (*gate.RunResult, error) {
		return approveResult(names[0]), nil
	}})
	lease := newTestLease("software-engineering", "needs_design", "completed")
	lease.LeaseGeneration = "opaque-generation"
	if err := runner.RunWorkflow(context.Background(), &lease); err != nil {
		t.Fatal(err)
	}
	field := reflect.ValueOf(p.opts).FieldByName("Lease")
	if !field.IsValid() || field.Interface() != (executor.LeaseRef{Token: lease.LeaseToken, Generation: lease.LeaseGeneration}) {
		t.Fatal("workflow did not carry the captured lease reference")
	}
}

func TestWorkerManagedLeaseRecordIdentity(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	if runtime.GOOS == "windows" {
		t.Skip("cross-process worktree locking requires unix")
	}
	repo := filepath.Join(t.TempDir(), "repo")
	initGitRepo(t, repo)
	if out, err := exec.Command("git", "-C", repo, "-c", "user.name=Test", "-c", "user.email=test@example.invalid", "commit", "--allow-empty", "-m", "initial").CombinedOutput(); err != nil {
		t.Fatalf("commit: %v\n%s", err, out)
	}
	base := filepath.Join(t.TempDir(), "managed")
	prov, err := executor.NewManagedWorktreeProvisioner(executor.ManagedWorktreeConfig{BaseDir: base})
	if err != nil {
		t.Fatal(err)
	}
	ref := executor.LeaseRef{Token: "token", Generation: "generation"}
	now := time.Now().UTC()
	leaser := &observationRenewer{reply: LeaseRenewal{Lease: ref, ServerTime: now, ExpiresAt: now.Add(time.Minute)}}
	gates := &wfMockGateRunner{fn: func(context.Context, []string, gate.StageOutput) (*gate.RunResult, error) {
		return &gate.RunResult{Accepted: false}, nil
	}}
	loop := NewWorkerLoop(leaser, &wfMockBackend{}, nil, func(string) (executor.RuntimeEngine, error) { return &wfMockEngine{}, nil }, prov, gates, WorkerIdentity{}, 1, time.Second, time.Second)
	loop.runs.cadence = time.Second
	lease := &executor.TaskLease{Run: fixtureRun(ref.Token, ref.Generation), TaskID: "task", LeaseToken: ref.Token, LeaseGeneration: ref.Generation, LeaseTimeout: time.Minute, Contract: executor.TaskContract{RepoURL: repo, GateNames: []string{"inspect"}}}
	err = loop.runTask(context.Background(), lease)
	var handled *executor.HandledRunError
	if !errors.As(err, &handled) {
		t.Fatalf("run=%v", err)
	}
	paths, err := filepath.Glob(filepath.Join(base, "*", "*", "record.json"))
	if err != nil || len(paths) != 1 {
		t.Fatalf("records=%v,%v", paths, err)
	}
	data, err := os.ReadFile(paths[0])
	if err != nil {
		t.Fatal(err)
	}
	var record executor.WorktreeRecord
	if err := json.Unmarshal(data, &record); err != nil {
		t.Fatal(err)
	}
	got, ok := record.LeaseReference()
	if !ok || got != ref || record.TaskID != lease.TaskID || !record.LastRenewalServerTime.Equal(now) {
		t.Fatalf("record identity/activity=%+v", record)
	}
	if record.RecoveryDisposition != executor.WorktreeInspectionOnly {
		t.Fatalf("preservation=%s", record.RecoveryDisposition)
	}
	if leaser.calls != 2 {
		t.Fatalf("expected admission and fresh managed entry renewals, got %d", leaser.calls)
	}
	t.Run("non_managed", func(t *testing.T) {
		leaser := &observationRenewer{reply: LeaseRenewal{Lease: ref, ServerTime: now, ExpiresAt: now.Add(time.Minute)}}
		loop := NewWorkerLoop(leaser, &wfMockBackend{}, nil, func(string) (executor.RuntimeEngine, error) {
			return &wfMockEngine{}, nil
		}, &wfMockProvisioner{rootDir: t.TempDir()}, gates, WorkerIdentity{}, 1, time.Second, time.Second)
		loop.runs.cadence = time.Second
		if err := loop.runTask(t.Context(), lease); !errors.As(err, &handled) {
			t.Fatalf("run=%v", err)
		}
		if leaser.calls != 1 {
			t.Fatalf("extra admission renewal: %d", leaser.calls)
		}
	})
}

type dispositionGuardProvider struct {
	wfMockProvisioner
	writes int
	values []string
}

func (p *dispositionGuardProvider) RecordWorkspaceDisposition(_ context.Context, _ *executor.Workspace, value string) error {
	p.writes++
	p.values = append(p.values, value)
	return nil
}

type verifiedDispositionGuardProvider struct{ *dispositionGuardProvider }

func (*verifiedDispositionGuardProvider) VerifiesTeardown() {}

type verifiedPlainGuardProvider struct{ wfMockProvisioner }

func (*verifiedPlainGuardProvider) VerifiesTeardown() {}

func TestWorkspaceDispositionGuardCapabilitiesAndLoss(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	for _, disposition := range []bool{false, true} {
		for _, verified := range []bool{false, true} {
			name := "plain"
			if disposition {
				name += "-disposition"
			}
			if verified {
				name += "-verified"
			}
			t.Run(name, func(t *testing.T) {
				recorder := &dispositionGuardProvider{}
				var provider executor.Provisioner = &wfMockProvisioner{}
				switch {
				case disposition && verified:
					provider = &verifiedDispositionGuardProvider{recorder}
				case disposition:
					provider = recorder
				case verified:
					provider = &verifiedPlainGuardProvider{}
				}
				h := newLeaseHandle(context.Background(), executor.LeaseBinding{TaskID: "task", Lease: executor.LeaseRef{Token: "token", Generation: "generation"}}, nil, nil)
				defer h.Retire()
				guarded := guardProvisioner(provider, h)
				d, hasDisposition := guarded.(executor.WorkspaceDispositionRecorder)
				_, hasVerifier := guarded.(executor.TeardownVerifier)
				if hasDisposition != disposition || hasVerifier != verified {
					t.Fatalf("guard capabilities: disposition=%v verifier=%v", hasDisposition, hasVerifier)
				}
				if !hasDisposition {
					return
				}
				ws := &executor.Workspace{RootDir: t.TempDir()}
				if err := d.RecordWorkspaceDisposition(h.Context(), ws, executor.WorktreeRecoveryUnsettled); err != nil || recorder.writes != 1 {
					t.Fatalf("disposition forwarding=%v, writes=%d", err, recorder.writes)
				}
				h.Lose(executor.LeaseLossExpired, nil)
				if err := d.RecordWorkspaceDisposition(context.Background(), ws, executor.WorktreeCleanupReady); !errors.Is(err, executor.ErrLeaseLost) || recorder.writes != 1 {
					t.Fatalf("loser wrote disposition: %v, writes=%d", err, recorder.writes)
				}
			})
		}
	}
}

// A direct gate helper uses the same finalizer retention as RunWorkflow.
func TestWorkflowRecoveryHelperPersistsInspection(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	p := &dispositionGuardProvider{}
	runner := NewWorkflowRunner(&wfMockBackend{}, nil, p, nil)
	runner.workspaceRecovery = executor.NewWorkspaceRecoveryState(false)
	runner.revisionBudget = executor.NewRevisionBudget(0)
	lease := newTestLease("software-engineering", "needs_design", "completed")
	ws := &executor.Workspace{RootDir: t.TempDir()}
	runner.finalizer = runner.newFinalizer(context.Background(), &lease)
	runner.finalizer.SetWorkspace(ws)
	if err := runner.handleBudgetExhaustion(context.Background(), &lease, ws, &process.ProcessDefinition{}, "work", "work", "done", "verification", 1, nil); err != nil {
		assertHandled(t, err)
	} else {
		t.Fatal("accepted escalation did not end the lease")
	}
	if len(p.values) == 0 || p.values[len(p.values)-1] != executor.WorktreeInspectionOnly {
		t.Fatalf("recovery helper disposition=%v", p.values)
	}
}

type partialManagedProvider struct {
	executor.LeaseWorkspaceProvisioner
	backend     *partialWorkspaceBackend
	cleanups    int
	beforeAck   bool
	ws          *executor.Workspace
	onProvision func()
}

func (p *partialManagedProvider) ScopeManagedLease(ref executor.LeaseRef, heartbeat time.Duration, anchor time.Time) (executor.LeaseWorkspaceProvisioner, error) {
	bound, err := p.LeaseWorkspaceProvisioner.ScopeManagedLease(ref, heartbeat, anchor)
	p.LeaseWorkspaceProvisioner = bound
	return p, err
}
func (p *partialManagedProvider) Provision(ctx context.Context, opts executor.ProvisionOpts) (*executor.Workspace, error) {
	ws, err := p.LeaseWorkspaceProvisioner.Provision(ctx, opts)
	p.ws = ws
	if err != nil {
		return ws, err
	}
	if p.onProvision != nil {
		p.onProvision()
		return ws, executor.ErrLeaseLost
	}
	return ws, errors.New("simulated unpublished allocation failure")
}
func (p *partialManagedProvider) Cleanup(ctx context.Context, ws *executor.Workspace) error {
	p.cleanups++
	p.beforeAck = p.beforeAck || !p.backend.acknowledged
	return p.LeaseWorkspaceProvisioner.Cleanup(ctx, ws)
}

type partialWorkspaceBackend struct {
	wfMockBackend
	acknowledged bool
	failErr      error
}

func (b *partialWorkspaceBackend) Fail(ctx context.Context, token, reason string) error {
	if b.failErr != nil {
		return b.failErr
	}
	if err := b.wfMockBackend.Fail(ctx, token, reason); err != nil {
		return err
	}
	b.acknowledged = true
	return nil
}
func TestWorkflowPartialAllocationCleanupAfterAcknowledgment(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	if runtime.GOOS == "windows" {
		t.Skip("cross-process worktree locking requires unix")
	}
	for _, mode := range []string{"loop", "standalone", "refused", "lost"} {
		t.Run(mode, func(t *testing.T) {
			repo := filepath.Join(t.TempDir(), "repo")
			initGitRepo(t, repo)
			if out, err := exec.Command("git", "-C", repo, "-c", "user.name=Test", "-c", "user.email=test@example.invalid", "commit", "--allow-empty", "-m", "initial").CombinedOutput(); err != nil {
				t.Fatalf("commit: %v\n%s", err, out)
			}
			base := filepath.Join(t.TempDir(), "managed")
			ref := executor.LeaseRef{Token: "token", Generation: "generation"}
			now := time.Now().UTC()
			backend := &partialWorkspaceBackend{}
			config := executor.ManagedWorktreeConfig{BaseDir: base}
			if mode != "loop" {
				config.Lease = &executor.ManagedWorktreeLease{Ref: ref, HeartbeatInterval: time.Second, ServerTime: now}
			}
			managed, err := executor.NewManagedWorktreeProvisioner(config)
			if err != nil {
				t.Fatal(err)
			}
			p := &partialManagedProvider{LeaseWorkspaceProvisioner: managed.(executor.LeaseWorkspaceProvisioner), backend: backend}
			lease := newTestLease("software-engineering", "needs_design", "completed")
			lease.LeaseToken, lease.LeaseGeneration = ref.Token, ref.Generation
			lease.Run = fixtureRun(ref.Token, ref.Generation)
			lease.Contract.RepoURL, lease.Contract.Branch = repo, ""
			lease.LeaseTimeout = time.Minute
			ctx := context.Background()
			if mode == "refused" {
				backend.failErr = errors.New("report refused")
			}
			if mode == "lost" {
				h := newLeaseHandle(ctx, executor.LeaseBinding{TaskID: lease.TaskID, Lease: ref}, nil, nil)
				defer h.Retire()
				ctx = h.Context()
				p.onProvision = func() { h.Lose(executor.LeaseLossExpired, nil) }
			}
			if mode == "loop" {
				leaser := &observationRenewer{reply: LeaseRenewal{Lease: ref, ServerTime: now, ExpiresAt: now.Add(time.Minute)}}
				loop := NewWorkerLoop(leaser, backend, nil, func(string) (executor.RuntimeEngine, error) { return &wfMockEngine{}, nil }, p, nil, WorkerIdentity{}, 1, time.Second, time.Second)
				loop.runs.cadence = time.Second
				err = loop.runTask(ctx, &lease)
			} else {
				runner := NewWorkflowRunner(backend, nil, p, nil)
				err = runner.RunWorkflow(ctx, &lease)
			}
			if mode == "lost" || mode == "refused" {
				if p.cleanups != 0 {
					t.Fatalf("recovery root cleaned %d times", p.cleanups)
				}
				if mode == "refused" {
					var refused *executor.TerminalReportError
					if !errors.As(err, &refused) {
						t.Fatalf("refusal=%v", err)
					}
				}
				if _, statErr := os.Stat(p.ws.RootDir); statErr != nil {
					t.Fatal(statErr)
				}
				return
			}
			var handled *executor.HandledRunError
			if !errors.As(err, &handled) {
				t.Errorf("accepted failure=%v", err)
			}
			if p.cleanups != 1 || p.beforeAck {
				t.Errorf("cleanups=%d before acknowledgment=%v", p.cleanups, p.beforeAck)
			}
			if p.ws == nil {
				t.Fatal("missing partial workspace")
			}
			if _, statErr := os.Stat(p.ws.RootDir); !os.IsNotExist(statErr) {
				t.Errorf("root retained: %v", statErr)
			}
			for _, name := range []string{"record.json", "quarantine.json"} {
				if _, statErr := os.Stat(filepath.Join(filepath.Dir(p.ws.RootDir), name)); !os.IsNotExist(statErr) {
					t.Errorf("%s remains: %v", name, statErr)
				}
			}
		})
	}
}

func TestLeaseWorkspaceCleanupIsIdempotent(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	base := &dispositionGuardProvider{}
	provider := &countedLeaseProvider{dispositionGuardProvider: base}
	h := newLeaseHandle(context.Background(), executor.LeaseBinding{}, nil, nil)
	defer h.Retire()
	ws := &executor.Workspace{RootDir: t.TempDir()}
	p := &leaseWorkspaceProvisioner{provider: provider, handle: h, workspace: ws}
	loop := &WorkerLoop{leaseWorkspace: p, provisioner: p}
	if err := p.Cleanup(context.Background(), ws); err != nil {
		t.Fatal(err)
	}
	finalizer := executor.NewRunFinalizer(context.Background(), executor.RunFinalizerConfig{Source: &wfMockBackend{}, Provisioner: loop.provisioner})
	finalizer.SetWorkspace(p.workspace)
	if err := finalizer.Finalize(context.Background(), executor.Finalization{Payload: executor.TerminalPayload{Kind: executor.TerminalReportComplete}}); err != nil {
		t.Fatal(err)
	}
	if provider.cleanups != 1 {
		t.Fatalf("cleanup called %d times", provider.cleanups)
	}
	if base.writes != 0 {
		t.Fatalf("stale workspace disposition writes=%d", base.writes)
	}
}

type countedLeaseProvider struct {
	*dispositionGuardProvider
	cleanups int
}

func (p *countedLeaseProvider) Cleanup(context.Context, *executor.Workspace) error {
	p.cleanups++
	return nil
}
func (*countedLeaseProvider) VerifiesTeardown() {}
func (*countedLeaseProvider) RecordWorkspaceRenewal(context.Context, *executor.Workspace, executor.LeaseRef, time.Time) error {
	return nil
}
func (p *countedLeaseProvider) ScopeManagedLease(executor.LeaseRef, time.Duration, time.Time) (executor.LeaseWorkspaceProvisioner, error) {
	return p, nil
}
func TestLeaseWorkspaceSetupErrorSafeTeardown(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	cause := errors.New("admission snapshot unavailable")
	for _, nilWorkspace := range []bool{false, true} {
		for _, method := range []string{"cleanup", "disposition"} {
			t.Run(fmt.Sprintf("%s/nil=%v", method, nilWorkspace), func(t *testing.T) {
				defer func() {
					if v := recover(); v != nil {
						t.Errorf("setup-error path panicked: %v", v)
					}
				}()
				p := &leaseWorkspaceProvisioner{setupErr: cause}
				ws := &executor.Workspace{RootDir: t.TempDir()}
				if nilWorkspace {
					ws = nil
				}
				var err error
				if method == "cleanup" {
					err = p.Cleanup(context.Background(), ws)
				} else {
					err = p.RecordWorkspaceDisposition(context.Background(), ws, executor.WorktreeRecoveryUnsettled)
				}
				if nilWorkspace {
					if err != nil {
						t.Fatal(err)
					}
				} else if !errors.Is(err, cause) {
					t.Fatalf("error=%v", err)
				}
			})
		}
	}
}
