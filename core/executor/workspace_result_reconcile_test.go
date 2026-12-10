package executor

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"wefthq.dev/weft/core/gate"
)

func TestWorkspaceResultRecordingFailureCharacterization(t *testing.T) {
	p, ws := resultFixture(t)
	recordPath := filepath.Join(filepath.Dir(ws.RootDir), worktreeRecordFileName)
	before, err := readWorktreeRecord(recordPath)
	if err != nil {
		t.Fatal(err)
	}
	anchor := before.LastRenewalServerTime
	expired, cancel := context.WithDeadline(context.Background(), time.Unix(1, 0))
	defer cancel()
	err = p.(WorkspaceRenewalRecorder).RecordWorkspaceRenewal(expired, ws, managedTestLease().Ref, anchor)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expired attempt: %v", err)
	}
	after, err := readWorktreeRecord(recordPath)
	if err != nil {
		t.Fatal(err)
	}
	if !after.LastRenewalServerTime.Equal(anchor) || !WorktreeRecordActivityStale(ws.RootDir) {
		t.Fatal("expired attempt must retain anchor and latch stale")
	}
	_, refused := CaptureWorkspaceResult(context.Background(), ws, managedTestLease().Ref)
	var recovery *WorkspaceResultRecoveryError
	if !errors.As(refused, &recovery) {
		t.Fatalf("expected typed recovery: %v", refused)
	}
	t.Logf("expired attempt: deadline exceeded; durable anchor unchanged; stale=true; capture=%s", recovery.Err)
	if err := p.(WorkspaceRenewalRecorder).RecordWorkspaceRenewal(context.Background(), ws, managedTestLease().Ref, anchor); err != nil {
		t.Fatal(err)
	}
	if WorktreeRecordActivityStale(ws.RootDir) {
		t.Fatal("healthy same-anchor recording did not clear latch")
	}
	if _, err := CaptureWorkspaceResult(context.Background(), ws, managedTestLease().Ref); err != nil {
		t.Fatalf("same-anchor repair control: %v", err)
	}
	t.Log("healthy same-anchor repair: stale=false; capture succeeds")
}

// This fixture supplies physical readiness without duplicating the worker
// subscription. The runtime must invoke it before either result-evidence check.
type resultReadinessProvider struct {
	Provisioner
	ws       *Workspace
	anchor   time.Time
	replayed int
}

func (p *resultReadinessProvider) Provision(context.Context, ProvisionOpts) (*Workspace, error) {
	return p.ws, nil
}
func (p *resultReadinessProvider) ReconcileWorkspaceResult(ctx context.Context, ws *Workspace, ref LeaseRef) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if ws != p.ws || ref != ws.ManagedIdentity.Lease {
		return errors.New("foreign fixture workspace")
	}
	p.replayed++
	return p.Provisioner.(WorkspaceRenewalRecorder).RecordWorkspaceRenewal(ctx, ws, ref, p.anchor)
}

type resultReadinessFailureGates struct{ run func() }

func (g resultReadinessFailureGates) RunGates(context.Context, []string, gate.StageOutput) (*gate.RunResult, error) {
	g.run()
	return &gate.RunResult{Accepted: true}, nil
}
func TestWorkspaceResultRuntimeReconcilesRecordingFailure(t *testing.T) {
	raw, ws := resultFixture(t)
	ref := ws.ManagedIdentity.Lease
	record, err := readWorktreeRecord(filepath.Join(filepath.Dir(ws.RootDir), worktreeRecordFileName))
	if err != nil {
		t.Fatal(err)
	}
	p := &resultReadinessProvider{Provisioner: raw, ws: ws, anchor: record.LastRenewalServerTime}
	gates := resultReadinessFailureGates{run: func() {
		expired, cancel := context.WithDeadline(context.Background(), time.Unix(1, 0))
		defer cancel()
		err := raw.(WorkspaceRenewalRecorder).RecordWorkspaceRenewal(expired, ws, ref, p.anchor)
		if !errors.Is(err, context.DeadlineExceeded) || !WorktreeRecordActivityStale(ws.RootDir) {
			t.Fatalf("record failure did not latch: %v", err)
		}
	}}
	lease := TaskLease{Run: RunBinding{RunID: ws.RunID}, TaskID: ws.TaskID, LeaseToken: ref.Token, LeaseGeneration: ref.Generation, Contract: TaskContract{RepoURL: ws.RepoURL}}
	source := &stubTaskSource{}
	engine := &stubEngine{}
	err = NewRunnerRuntime(lease, p, engine, gates, source).Run(withEffectFixtureGrant(t.Context(), lease))
	if err != nil {
		var recovery *ExternalEffectRecoveryError
		if !errors.As(err, &recovery) {
			t.Fatalf("unexpected runtime refusal: %v", err)
		}
		if engine.callCount != 1 || source.completed || source.failed || source.escalated {
			t.Fatal("unexpected engine or terminal side effects")
		}
		t.Logf("engine completed; optional readiness calls=%d; settlement recovery cause=%v; complete=false fail=false", p.replayed, recovery.Err)
		t.Errorf("expected valid result after one recording failure; runtime did not invoke available readiness capability: %v", recovery.Err)
		// Confirm the available proposed capability repairs the exact same anchor.
		if repairErr := p.ReconcileWorkspaceResult(t.Context(), ws, ref); repairErr != nil {
			t.Fatal(repairErr)
		}
		if _, captureErr := CaptureWorkspaceResult(t.Context(), ws, ref); captureErr != nil {
			t.Fatal(captureErr)
		}
		t.Log("explicit readiness fixture control repaired same anchor and capture succeeded")
	} else if p.replayed != 1 || !source.completed || source.lastResult.WorkspaceResultRef == nil {
		t.Fatal("missing readiness call or named completion")
	}
}

func TestWorkspaceResultLateFailureAfterSettlement(t *testing.T) {
	p, ws := resultFixture(t)
	ref := ws.ManagedIdentity.Lease
	if err := CheckExternalEffectsSettled(t.Context(), ws, ref); err != nil {
		t.Fatal(err)
	}
	record, err := readWorktreeRecord(filepath.Join(filepath.Dir(ws.RootDir), worktreeRecordFileName))
	if err != nil {
		t.Fatal(err)
	}
	expired, cancel := context.WithDeadline(t.Context(), time.Unix(1, 0))
	cancel()
	if err := p.(WorkspaceRenewalRecorder).RecordWorkspaceRenewal(expired, ws, ref, record.LastRenewalServerTime); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal(err)
	}
	_, err = CaptureWorkspaceResult(t.Context(), ws, ref)
	var recovery *WorkspaceResultRecoveryError
	if !errors.As(err, &recovery) {
		t.Fatalf("late stale evidence escaped capture: %v", err)
	}
}
