package landqueue

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	wire "wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/transport"
)

func holdQueue(t *testing.T) (*os.Root, *Journal) {
	t.Helper()
	dir, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = dir.Close() })
	id, err := NewID()
	if err != nil {
		t.Fatal(err)
	}
	return dir, NewJournal(id, Manifest{Version: 1, Scope: holdTestScope(), GitProvider: "git", VerificationProvider: "verify", Items: []Item{{
		Key: "fixture-item", Manual: &ManualReference{Engine: "fixture", SessionRef: "session"}, ReviewRef: "review",
		Source: wire.GitLandSource{Repository: "repo", Ref: "refs/heads/result", BaseOID: strings.Repeat("1", 40), HeadOID: strings.Repeat("2", 40)},
	}}})
}

func admitFixture(_ context.Context, item Item) (Admission, *Failure) {
	return Admission{Source: item.Source, OwnerInput: item.OwnerInput}, nil
}

type waitingApplyGit struct {
	queueGit
	started chan struct{}
	finish  chan struct{}
}

func (g *waitingApplyGit) Apply(ctx context.Context, req wire.GitLandApplyRequest) (wire.GitLandApplyResponse, error) {
	close(g.started)
	<-g.finish
	return g.queueGit.Apply(ctx, req)
}

func TestLandHoldSetWaitsForAdmittedApply(t *testing.T) {
	dir, j := holdQueue(t)
	scope := j.Manifest.Scope
	unlockRun, err := Lock(t.Context(), dir, scope)
	if err != nil {
		t.Fatal(err)
	}
	defer unlockRun()
	store := NewHoldStore(dir)
	git := &waitingApplyGit{queueGit: queueGit{target: strings.Repeat("1", 40)}, started: make(chan struct{}), finish: make(chan struct{})}
	c := Coordinator{Git: git, Verifier: queueGreen{}, Ports: Ports{Admit: admitFixture, CheckHold: store.Check}}
	runDone := make(chan Report, 1)
	go func() { runDone <- c.Run(t.Context(), dir, j) }()
	select {
	case <-git.started:
	case report := <-runDone:
		t.Fatalf("queue stopped before Apply: %+v", report)
	case <-time.After(5 * time.Second):
		close(git.finish)
		t.Fatal("timed out waiting for Apply")
	}
	setDone := make(chan error, 1)
	setStarted := make(chan struct{})
	go func() {
		close(setStarted)
		_, err := store.Set(t.Context(), scope, "deploy", "operator")
		setDone <- err
	}()
	<-setStarted
	select {
	case err := <-setDone:
		close(git.finish)
		<-runDone
		t.Fatalf("Set returned before Apply settled: %v", err)
	case <-time.After(75 * time.Millisecond):
	}
	close(git.finish)
	if err := <-setDone; err != nil {
		t.Fatal(err)
	}
	saved, err := Load(dir, j.ID, scope.Project)
	if err != nil || saved.Items[0].Receipt == nil {
		t.Errorf("Set returned before the apply receipt was journaled: %v", err)
	}
	if report := <-runDone; report.Outcome != AllLanded {
		t.Fatalf("admitted update did not settle: %+v", report)
	}
}

type holdSettingVerifier struct {
	queueGreen
	set func() error
}

func (v holdSettingVerifier) Verify(ctx context.Context, req wire.GitLandPrepareResponse) (Verification, *Failure) {
	if err := v.set(); err != nil {
		return Verification{}, journalFailure(err)
	}
	return v.queueGreen.Verify(ctx, req)
}

func TestLandHoldAfterPreItemCheckIsReadUnderEffectLock(t *testing.T) {
	dir, j := holdQueue(t)
	store := NewHoldStore(dir)
	git := &queueGit{target: strings.Repeat("1", 40)}
	verification := holdSettingVerifier{set: func() error {
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		_, err := store.Set(ctx, j.Manifest.Scope, "deploy", "operator")
		return err
	}}
	checks := 0
	c := Coordinator{Git: git, Verifier: verification, Ports: Ports{Admit: admitFixture,
		CheckHold: func(ctx context.Context, scope wire.GitLandScope) *Failure {
			checks++
			if checks == 2 {
				probe, cancel := context.WithTimeout(ctx, 40*time.Millisecond)
				defer cancel()
				unlock, err := lockTargetEffect(probe, dir, scope)
				if err == nil {
					unlock()
					t.Error("final hold check ran outside the effect lock")
				} else if !errors.Is(err, context.DeadlineExceeded) {
					t.Errorf("probing the effect lock: %v", err)
				}
			}
			return store.Check(ctx, scope)
		}}}
	report := c.Run(t.Context(), dir, j)
	if checks != 2 || report.Reason != Held || report.BlockingItem != "fixture-item" || len(git.applied) != 0 {
		t.Fatalf("hold missed before conditional update: checks=%d writes=%v report=%+v", checks, git.applied, report)
	}
}

func TestConcurrentHoldSetAndReleaseSerialize(t *testing.T) {
	dir, j := holdQueue(t)
	scope := j.Manifest.Scope
	store := NewHoldStore(dir)
	initial, err := store.Set(t.Context(), scope, "original", "operator")
	if err != nil {
		t.Fatal(err)
	}
	unlock, err := lockTargetEffect(t.Context(), dir, scope)
	if err != nil {
		t.Fatal(err)
	}

	setDone, releaseDone := make(chan error, 1), make(chan error, 1)
	started := make(chan struct{}, 2)
	go func() {
		started <- struct{}{}
		_, err := store.Set(t.Context(), scope, "replacement", "operator")
		setDone <- err
	}()
	go func() {
		started <- struct{}{}
		_, err := store.Release(t.Context(), scope, initial.Revision)
		releaseDone <- err
	}()
	<-started
	<-started
	select {
	case err := <-setDone:
		unlock()
		<-releaseDone
		t.Fatalf("Set bypassed the effect lock: %v", err)
	case err := <-releaseDone:
		unlock()
		<-setDone
		t.Fatalf("Release bypassed the effect lock: %v", err)
	case <-time.After(75 * time.Millisecond):
		unlock()
	}
	if err := <-setDone; err != nil {
		t.Fatal(err)
	}
	wantRevision := initial.Revision + 1
	if err := <-releaseDone; err == nil {
		wantRevision++
	} else if !strings.Contains(err.Error(), "not the expected") {
		t.Fatalf("release failed for a reason other than a stale revision: %v", err)
	}
	if _, err := store.Release(t.Context(), scope, initial.Revision); err == nil {
		t.Fatal("stale release succeeded")
	}
	got, err := store.Status(scope)
	if err != nil || !got.Active || got.Reason != "replacement" || got.Revision != wantRevision {
		t.Fatalf("concurrent hold updates lost a revision: %+v, %v", got, err)
	}
}

func TestLandHoldDisclosesUnconfirmedWrite(t *testing.T) {
	dir, j := holdQueue(t)
	store := NewHoldStore(dir)
	git := &lostReceiptGit{queueGit: queueGit{target: strings.Repeat("1", 40)}}
	c := Coordinator{Git: git, Verifier: queueGreen{}, Ports: Ports{Admit: admitFixture, CheckHold: store.Check}}
	if report := c.Run(t.Context(), dir, j); report.Reason != Reason(wire.GitLandWriteUnconfirmed) {
		t.Fatalf("expected an uncertain write: %+v", report)
	}
	hold, err := store.Set(t.Context(), j.Manifest.Scope, "deploy", "operator")
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(hold)
	if err != nil || !strings.Contains(string(raw), `"write_unconfirmed":true`) {
		t.Errorf("hold acknowledgment omitted the unconfirmed write: %s, %v", raw, err)
	}
	if report := c.Run(t.Context(), dir, j); report.Outcome != AllLanded || len(git.applied) != 1 {
		t.Fatalf("recovery must confirm the original write while held: %+v", report)
	}
	status, err := store.Status(j.Manifest.Scope)
	if err != nil {
		t.Fatal(err)
	}
	raw, err = json.Marshal(status)
	if err != nil || strings.Contains(string(raw), `"write_unconfirmed":true`) {
		t.Fatalf("hold still reports an unconfirmed write after recovery: %s, %v", raw, err)
	}
}

type refusingApplyGit struct{ queueGit }

func (g *refusingApplyGit) Apply(context.Context, wire.GitLandApplyRequest) (wire.GitLandApplyResponse, error) {
	return wire.GitLandApplyResponse{}, &transport.ProtocolError{
		Code: "CONFLICT", Message: "source ref moved",
		Details: map[string]any{"error_kind": string(wire.GitLandSourceMoved)},
	}
}

func TestLandHoldAfterDefiniteRefusalHasNoUnconfirmedWrite(t *testing.T) {
	dir, j := holdQueue(t)
	store := NewHoldStore(dir)
	git := &refusingApplyGit{queueGit: queueGit{target: strings.Repeat("1", 40)}}
	c := Coordinator{Git: git, Verifier: queueGreen{}, Ports: Ports{Admit: admitFixture, CheckHold: store.Check}}
	if report := c.Run(t.Context(), dir, j); report.Outcome != Refused || report.Reason != Reason(wire.GitLandSourceMoved) {
		t.Fatalf("expected a definite apply refusal: %+v", report)
	}
	saved, err := Load(dir, j.ID, j.Manifest.Scope.Project)
	if err != nil || saved.Items[0].Write != nil {
		t.Fatalf("definite refusal left a durable pending intent: %v", err)
	}
	hold, err := store.Set(t.Context(), j.Manifest.Scope, "deploy", "operator")
	if err != nil || hold.WriteUnconfirmed || hold.WriteEvidenceError != "" {
		t.Fatalf("definite refusal reported as uncertain: %+v, %v", hold, err)
	}
}
