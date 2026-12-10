package executor

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"wefthq.dev/weft/core/gate"
)

func TestRuntimeExternalEffectEveryInvocation(t *testing.T) {
	for _, mode := range []string{"initial", "transient_retry", "gate_revision", "engine_error", "postcheck_unreadable"} {
		t.Run(mode, func(t *testing.T) {
			lease, p, source, repo := newFlatManagedProbe(t)
			remote := filepath.Join(t.TempDir(), "remote.git")
			worktreeCharacterizationGit(t, repo, "init", "--bare", "-q", remote)
			worktreeCharacterizationGit(t, repo, "remote", "add", "origin", remote)
			engine := &flatProbeEngine{run: func(ws *Workspace, call int) (gate.StageOutput, error) {
				if mode == "transient_retry" && call == 1 {
					return gate.StageOutput{}, errors.New("HTTP 429")
				}
				if mode == "gate_revision" && call == 1 {
					return gate.StageOutput{}, nil
				}
				if mode == "postcheck_unreadable" {
					return gate.StageOutput{}, os.RemoveAll(remote)
				}
				managedCommit(t, ws.RootDir, "answer")
				worktreeCharacterizationGit(t, ws.RootDir, "push", "origin", "HEAD:refs/heads/forced")
				if mode == "engine_error" {
					return gate.StageOutput{}, errors.New("HTTP 429 after write")
				}
				return gate.StageOutput{}, nil
			}}
			gates := 0
			rt := NewRunnerRuntime(lease, p, engine, flatProbeGates{func() (*gate.RunResult, error) {
				gates++
				if mode != "gate_revision" || gates > 1 {
					t.Fatal("dependent gate ran after external publication")
				}
				return &gate.RunResult{Accepted: false, Violations: []gate.Violation{{Type: "fixture", Description: "revise"}}}, nil
			}}, source)
			rt.retryWaitFunc = func(context.Context, time.Duration) error { return nil }
			err := rt.Run(withEffectFixtureGrant(t.Context(), lease))
			if len(source.results) != 0 || source.fails != 0 || p.cleanupCalls != 0 {
				t.Fatalf("unexpected terminal fallback/cleanup: result=%d fail=%d cleanup=%d err=%v", len(source.results), source.fails, p.cleanupCalls, err)
			}
			if mode == "postcheck_unreadable" {
				// An unsettled observation is settled once as an inspection escalation.
				var recovery *ExternalEffectRecoveryError
				var handled *HandledRunError
				if !errors.As(err, &recovery) || !errors.As(err, &handled) || handled.Reason != "EXTERNAL_EFFECT_RECOVERY_REQUIRED" || source.escalations != 1 {
					t.Fatalf("unsettled check not escalated once: %v source=%+v", err, source)
				}
			} else {
				var violation *ExternalEffectViolationError
				var handled *HandledRunError
				if !errors.As(err, &violation) || !errors.As(err, &handled) || source.escalations != 1 {
					t.Fatalf("violation not handled once: %v source=%+v", err, source)
				}
			}
			wantCalls, wantGates := 1, 0
			if mode == "transient_retry" {
				wantCalls = 2
			}
			if mode == "gate_revision" {
				wantCalls, wantGates = 2, 1
			}
			if engine.calls != wantCalls || gates != wantGates {
				t.Fatalf("dependent work after effect: engine=%d gates=%d", engine.calls, gates)
			}
			if _, err := os.Stat(p.allocated.RootDir); err != nil {
				t.Fatalf("inspection tree lost: %v", err)
			}
		})
	}
}

func TestExternalEffectRecordConcurrentRenewal(t *testing.T) {
	p, ws := resultFixture(t)
	engine := &flatProbeEngine{run: func(*Workspace, int) (gate.StageOutput, error) { return gate.StageOutput{}, nil }}
	if _, err := executeObservedFixture(t.Context(), t.Context(), engine, effectLease(ws), ws, ExternalEffectInvocation{Required: true}); err != nil {
		t.Fatal(err)
	}
	ref := ws.ManagedIdentity.Lease
	path := filepath.Join(filepath.Dir(ws.RootDir), worktreeRecordFileName)
	r, err := readWorktreeRecord(path)
	if err != nil {
		t.Fatal(err)
	}
	anchor := r.LastRenewalServerTime.Add(time.Second)
	entered, renewing := make(chan struct{}), make(chan struct{})
	done := make(chan error, 2)
	go func() {
		done <- updateEffectRecord(withEffectFixtureGrant(t.Context(), effectLease(ws)), t.Context(), ws, ref, func(r *WorktreeRecord) error {
			close(entered)
			<-renewing
			copy := *r.ExternalEffect
			copy.Status = "pending"
			copy.PostDigest = ""
			r.ExternalEffect = &copy
			return nil
		})
	}()
	<-entered
	go func() {
		close(renewing)
		done <- p.(WorkspaceRenewalRecorder).RecordWorkspaceRenewal(t.Context(), ws, ref, anchor)
	}()
	for range 2 {
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	}
	r, err = readWorktreeRecord(path)
	if err != nil || r.ExternalEffect.Status != "pending" || !r.LastRenewalServerTime.Equal(anchor) {
		t.Fatalf("writer clobbered evidence: %+v %v", r, err)
	}
	if err := p.Cleanup(t.Context(), ws); err == nil {
		t.Fatal("pending invocation was cleaned")
	}
	cp := &GateCheckpoint{WorkspacePath: ws.RootDir, LeaseToken: ref.Token, LeaseGeneration: ref.Generation, TaskID: ws.TaskID}
	var recovery *ExternalEffectRecoveryError
	if err := CheckCheckpointExternalEffects(t.Context(), cp, true); !errors.As(err, &recovery) {
		t.Fatalf("pending checkpoint admitted: %v", err)
	}
}

func TestExternalEffectRecordVersions(t *testing.T) {
	_, ws := resultFixture(t)
	path := filepath.Join(filepath.Dir(ws.RootDir), worktreeRecordFileName)
	r, err := readWorktreeRecord(path)
	if err != nil {
		t.Fatal(err)
	}
	r.Version = 3
	r.ExternalEffect = nil
	if err := writeWorktreeRecord(path, *r); err != nil {
		t.Fatal(err)
	}
	old, err := readWorktreeRecord(path)
	if err != nil || old.RunID != ws.RunID {
		t.Fatalf("historical v3 unreadable: %+v %v", old, err)
	}
	if _, ok := old.LeaseReference(); !ok {
		t.Fatal("v3 lease lost")
	}
	var recovery *ExternalEffectRecoveryError
	if err := CheckExternalEffectsSettled(t.Context(), ws, ws.ManagedIdentity.Lease); !errors.As(err, &recovery) {
		t.Fatalf("legacy observation invented: %v", err)
	}
}

func TestExternalEffectPreservesAcknowledgedRenewal(t *testing.T) {
	p, ws := resultFixture(t)
	path := filepath.Join(filepath.Dir(ws.RootDir), worktreeRecordFileName)
	r, err := readWorktreeRecord(path)
	if err != nil {
		t.Fatal(err)
	}
	acknowledged := r.LastRenewalServerTime.Add(time.Hour)
	engine := &flatProbeEngine{run: func(w *Workspace, _ int) (gate.StageOutput, error) {
		if err := p.(WorkspaceRenewalRecorder).RecordWorkspaceRenewal(t.Context(), w, w.ManagedIdentity.Lease, acknowledged); err != nil {
			t.Fatal(err)
		}
		return gate.StageOutput{}, nil
	}}
	if _, err := executeObservedFixture(t.Context(), t.Context(), engine, effectLease(ws), ws, ExternalEffectInvocation{Required: true}); err != nil {
		t.Fatal(err)
	}
	r, err = readWorktreeRecord(path)
	if err != nil || !r.LastRenewalServerTime.Equal(acknowledged) {
		t.Fatalf("observer lost acknowledged renewal time: %+v %v", r, err)
	}
}
