package worker

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
)

// The factory stays unbound; ScopeManagedLease returns a distinct forwarding
// provider so this fixture cannot accidentally bind the original loop's factory.
type failureWiringProvider struct {
	executor.LeaseWorkspaceProvisioner
	audit *failureWiringAudit
	bound bool
}

type failureWiringAudit struct {
	t                              *testing.T
	ws                             *executor.Workspace
	events                         []string
	scopes, dispositions, cleanups int
	acknowledged                   bool
}

func (p *failureWiringProvider) ScopeManagedLease(ref executor.LeaseRef, heartbeat time.Duration, anchor time.Time) (executor.LeaseWorkspaceProvisioner, error) {
	bound, err := p.LeaseWorkspaceProvisioner.ScopeManagedLease(ref, heartbeat, anchor)
	if err != nil {
		return nil, err
	}
	p.audit.scopes++
	return &failureWiringProvider{LeaseWorkspaceProvisioner: bound, audit: p.audit, bound: true}, nil
}

func (p *failureWiringProvider) Provision(ctx context.Context, opts executor.ProvisionOpts) (*executor.Workspace, error) {
	if !p.bound {
		p.audit.t.Error("provision reached the unbound factory")
	}
	ws, err := p.LeaseWorkspaceProvisioner.Provision(ctx, opts)
	p.audit.ws = ws
	if err == nil {
		p.audit.events = append(p.audit.events, "provision")
	}
	return ws, err
}

func (p *failureWiringProvider) RecordWorkspaceDisposition(ctx context.Context, ws *executor.Workspace, value string) error {
	if !p.bound {
		p.audit.t.Error("disposition reached the unbound factory")
	}
	if value == executor.WorktreeCleanupReady && !p.audit.acknowledged {
		p.audit.t.Error("cleanup disposition preceded Fail acknowledgment")
	}
	if err := p.LeaseWorkspaceProvisioner.RecordWorkspaceDisposition(ctx, ws, value); err != nil {
		return err
	}
	if value == executor.WorktreeCleanupReady {
		p.audit.assertRecordDisposition(value)
		p.audit.dispositions++
		p.audit.events = append(p.audit.events, "cleanup-ready")
	}
	return nil
}

func (p *failureWiringProvider) Cleanup(ctx context.Context, ws *executor.Workspace) error {
	if !p.bound || !p.audit.acknowledged {
		p.audit.t.Error("cleanup requires bound provider and Fail acknowledgment")
	}
	p.audit.assertRecordDisposition(executor.WorktreeCleanupReady)
	p.audit.cleanups++
	p.audit.events = append(p.audit.events, "cleanup")
	return p.LeaseWorkspaceProvisioner.Cleanup(ctx, ws)
}

func (a *failureWiringAudit) assertRecordDisposition(want string) {
	a.t.Helper()
	if a.ws == nil {
		a.t.Fatal("no managed workspace was provisioned")
	}
	if _, err := os.Stat(a.ws.RootDir); err != nil {
		a.t.Fatalf("root missing before cleanup: %v", err)
	}
	data, err := os.ReadFile(filepath.Join(filepath.Dir(a.ws.RootDir), "record.json"))
	if err != nil {
		a.t.Fatal(err)
	}
	var record executor.WorktreeRecord
	if err := json.Unmarshal(data, &record); err != nil {
		a.t.Fatal(err)
	}
	if record.RecoveryDisposition != want {
		a.t.Fatalf("durable disposition = %q, want %q", record.RecoveryDisposition, want)
	}
}

type failureWiringBackend struct {
	wfMockBackend
	audit *failureWiringAudit
}

func (b *failureWiringBackend) Fail(ctx context.Context, token, reason string) error {
	if !strings.Contains(reason, "create engine:") {
		b.audit.t.Fatalf("not the generic engine-failure fallback: %s", reason)
	}
	b.audit.assertRecordDisposition(executor.WorktreeRecoveryUnsettled)
	if b.audit.cleanups != 0 {
		b.audit.t.Error("cleanup preceded Fail")
	}
	if err := b.wfMockBackend.Fail(ctx, token, reason); err != nil {
		return err
	}
	b.audit.acknowledged = true
	b.audit.events = append(b.audit.events, "fail-acknowledged")
	return nil
}

type failureWiringCheckpoints struct {
	*cpMockCheckpointStore
	audit *failureWiringAudit
}

func (s *failureWiringCheckpoints) DeleteCheckpoint(ctx context.Context, task string) error {
	if !s.audit.acknowledged {
		s.audit.t.Error("checkpoint deletion preceded Fail acknowledgment")
	}
	s.audit.assertRecordDisposition(executor.WorktreeRecoveryUnsettled)
	if err := s.cpMockCheckpointStore.DeleteCheckpoint(ctx, task); err != nil {
		return err
	}
	s.audit.events = append(s.audit.events, "checkpoint-deleted")
	return nil
}

func TestManagedWorkspaceGenericFailureScopedCleanupWiring(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	if runtime.GOOS == "windows" {
		t.Skip("cross-process worktree locking requires unix")
	}
	repo := filepath.Join(t.TempDir(), "repo")
	initGitRepo(t, repo)
	if out, err := exec.Command("git", "-C", repo, "-c", "user.name=Test", "-c", "user.email=test@example.invalid", "-c", "commit.gpgsign=false", "commit", "--allow-empty", "-m", "initial").CombinedOutput(); err != nil {
		t.Fatalf("commit: %v\n%s", err, out)
	}
	base := filepath.Join(t.TempDir(), "managed")
	managed, err := executor.NewManagedWorktreeProvisioner(executor.ManagedWorktreeConfig{BaseDir: base})
	if err != nil {
		t.Fatal(err)
	}
	audit := &failureWiringAudit{t: t}
	factory := &failureWiringProvider{LeaseWorkspaceProvisioner: managed.(executor.LeaseWorkspaceProvisioner), audit: audit}
	backend := &failureWiringBackend{audit: audit}
	ref := executor.LeaseRef{Token: "failure-token", Generation: "failure-generation"}
	now := time.Now().UTC()
	leaser := &observationRenewer{reply: LeaseRenewal{Lease: ref, ServerTime: now, ExpiresAt: now.Add(time.Minute)}}
	// Provision succeeds, then engine creation fails before any engine effects.
	// This generic workflow error must be reported and cleaned by the scoped loop.
	engineCalls := 0
	loop := NewWorkerLoop(leaser, backend, nil, func(string) (executor.RuntimeEngine, error) {
		engineCalls++
		return nil, errors.New("injected engine factory failure")
	}, factory, nil, WorkerIdentity{}, 1, time.Second, time.Second)
	loop.runs.cadence = time.Second
	checkpoints := &failureWiringCheckpoints{cpMockCheckpointStore: newCPMockCheckpointStore(), audit: audit}
	loop.SetCheckpointStore(checkpoints)
	lease := newTestLease("software-engineering", "needs_design", "completed")
	lease.LeaseToken, lease.LeaseGeneration = ref.Token, ref.Generation
	lease.Run = fixtureRun(ref.Token, ref.Generation)
	lease.Contract.RepoURL, lease.Contract.Branch = repo, ""
	err = loop.runTask(t.Context(), &lease)
	var handled *executor.HandledRunError
	if !errors.As(err, &handled) {
		t.Fatalf("generic failure was not handled: %v", err)
	}
	if factory.bound || loop.provisioner != factory || loop.leaseWorkspace != nil {
		t.Fatal("original loop was unexpectedly rebound")
	}
	if audit.scopes != 1 || audit.dispositions != 1 || audit.cleanups != 1 || engineCalls != 1 {
		t.Fatalf("scopes=%d cleanup-ready writes=%d cleanups=%d engine calls=%d", audit.scopes, audit.dispositions, audit.cleanups, engineCalls)
	}
	want := []string{"provision", "fail-acknowledged", "checkpoint-deleted", "cleanup-ready", "cleanup"}
	if !reflect.DeepEqual(audit.events, want) {
		t.Fatalf("events=%v, want %v", audit.events, want)
	}
	if len(backend.failCalls) != 1 || leaser.calls != 1 {
		t.Fatalf("Fail calls=%d admission renewals=%d", len(backend.failCalls), leaser.calls)
	}
	for _, path := range []string{audit.ws.RootDir, filepath.Join(filepath.Dir(audit.ws.RootDir), "record.json"), filepath.Join(filepath.Dir(audit.ws.RootDir), "quarantine.json")} {
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Errorf("managed material remains at %s: %v", path, err)
		}
	}
	markers, err := filepath.Glob(filepath.Join(base, "*", "*", "quarantine.json"))
	if err != nil || len(markers) != 0 {
		t.Fatalf("quarantine markers=%v: %v", markers, err)
	}
}
