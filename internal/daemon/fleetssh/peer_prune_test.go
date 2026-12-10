package fleetssh

import (
	"bytes"
	"context"
	"errors"
	"io"
	"strings"
	"testing"
	"time"
)

func TestRunPeerRequiresPruneCallback(t *testing.T) {
	e := fixtureEnrollment()
	var wire bytes.Buffer
	reached := false
	err := RunPeer(t.Context(), strings.NewReader(""), &wire, e.Contract, fixtureRegistration(e), PeerOptions{}, func(PeerSession) error {
		reached = true
		return nil
	})
	if !errors.Is(err, ErrPeerPruneRequired) {
		t.Fatalf("RunPeer without prune = %v, want ErrPeerPruneRequired", err)
	}
	if wire.Len() != 0 || reached {
		t.Fatalf("nil-prune refusal wrote %d bytes; reached ready = %v", wire.Len(), reached)
	}
}

func TestPeerPrunesOnceBeforeReady(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	e := fixtureEnrollment()
	a := &fixtureAuthority{}
	local, remote := fixturePipe(t, ctx)
	done := make(chan error, 1)
	go func() {
		defer func() { _ = local.Close() }()
		done <- ServeSession(ctx, local, local, e, a)
	}()
	prunes := 0
	prunedBeforeReady := false
	err := RunPeer(ctx, remote, remote, e.Contract, fixtureRegistration(e), PeerOptions{Prune: func(context.Context) error {
		prunes++
		return nil
	}}, func(PeerSession) error {
		prunedBeforeReady = prunes == 1
		return nil
	})
	_ = remote.Close()
	<-done
	if err != nil {
		t.Fatalf("RunPeer: %v", err)
	}
	if prunes != 1 || !prunedBeforeReady {
		t.Fatalf("prune calls = %d, ran once before ready = %v", prunes, prunedBeforeReady)
	}
}

func TestPeerPruneBudget(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	e := fixtureEnrollment()
	a := &fixtureAuthority{}
	local, remote := fixturePipe(t, ctx)
	done := make(chan error, 1)
	go func() {
		defer func() { _ = local.Close() }()
		done <- ServeSession(ctx, local, local, e, a)
	}()
	now := time.Now()
	var deadline time.Time
	var hasDeadline bool
	err := RunPeer(ctx, remote, remote, e.Contract, fixtureRegistration(e), PeerOptions{Prune: func(pctx context.Context) error {
		deadline, hasDeadline = pctx.Deadline()
		return nil
	}}, func(PeerSession) error { return nil })
	_ = remote.Close()
	<-done
	if err != nil {
		t.Fatalf("RunPeer: %v", err)
	}
	if !hasDeadline || deadline.After(now.Add(peerPruneBudget)) {
		t.Fatalf("prune deadline = %v (has=%v), want no later than now+%s", deadline, hasDeadline, peerPruneBudget)
	}
}

func TestPeerPruneErrorStillReachesReady(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	e := fixtureEnrollment()
	a := &fixtureAuthority{}
	local, remote := fixturePipe(t, ctx)
	done := make(chan error, 1)
	go func() {
		defer func() { _ = local.Close() }()
		done <- ServeSession(ctx, local, local, e, a)
	}()
	reached := false
	err := RunPeer(ctx, remote, remote, e.Contract, fixtureRegistration(e), PeerOptions{Prune: func(context.Context) error {
		return errors.New("prune failed")
	}}, func(PeerSession) error {
		reached = true
		return nil
	})
	_ = remote.Close()
	serverErr := <-done
	if err != nil {
		t.Fatalf("prune failure ended the session: %v", err)
	}
	if !reached {
		t.Fatal("session did not reach ready after a prune failure")
	}
	if serverErr != nil && !errors.Is(serverErr, io.EOF) {
		t.Fatalf("coordinator error after prune failure: %v", serverErr)
	}
}

type dynamicCodeError struct{ code string }

func (e dynamicCodeError) Error() string     { return "dynamic code" }
func (e dynamicCodeError) ErrorCode() string { return e.code }

func TestPruneFailureCauseRejectsDynamicCode(t *testing.T) {
	if got := pruneFailureCause(dynamicCodeError{code: "lease-tok-123"}); got != "error" {
		t.Fatalf("dynamic error code cause = %q, want error", got)
	}
	if got := pruneFailureCause(refusalCode(codeWrongMode)); got != codeWrongMode {
		t.Fatalf("declared code cause = %q, want %q", got, codeWrongMode)
	}
	if got := pruneFailureCause(context.DeadlineExceeded); got != "deadline_exceeded" {
		t.Fatalf("deadline cause = %q, want deadline_exceeded", got)
	}
}
