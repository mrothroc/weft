//go:build linux || darwin

package execproc

import (
	"context"
	"errors"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"
)

type startFailureObserver struct {
	trace                []string
	nonce                string
	proof                ProcessEvidence
	beforeErr, finishErr error
}

func (o *startFailureObserver) BeforeStart(_ context.Context, nonce string) error {
	o.trace = append(o.trace, "before")
	o.nonce = nonce
	return o.beforeErr
}
func (o *startFailureObserver) Started(context.Context, ProcessIdentity) error {
	o.trace = append(o.trace, "started")
	return nil
}
func (o *startFailureObserver) Finished(_ context.Context, e ProcessEvidence) error {
	o.trace = append(o.trace, "finished")
	o.proof = e
	return o.finishErr
}

type startFailureCollector struct {
	observer *startFailureObserver
	cancel   context.CancelFunc
	failures []error
	proof    ProcessEvidence
}

func (c *startFailureCollector) Register(ctx context.Context, nonce string) error {
	if ctx.Err() != nil || c.observer.nonce != nonce || c.observer.beforeErr != nil {
		return errors.New("local registration preceded durable acknowledgment")
	}
	if c.cancel != nil {
		c.cancel()
	}
	return nil
}
func (c *startFailureCollector) Finished(_ context.Context, e ProcessEvidence) error {
	c.proof = e
	return nil
}
func (c *startFailureCollector) ProcessFailure(ctx context.Context, err error) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	c.failures = append(c.failures, err)
	return nil
}

func TestStartFailureFreezesAcknowledgedNotStarted(t *testing.T) {
	for _, tc := range []struct {
		name     string
		evidence ProcessEvidence
	}{
		{"unproven_diagnostic", ProcessEvidence{Nonce: "untrusted", NotStarted: true, DrainKnown: true}},
		{"post_start_diagnostic", ProcessEvidence{Nonce: "untrusted", Joined: true, DrainKnown: true, Leader: ProcessIdentity{PID: 42, Group: 42, Birth: "started"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			failure := &StartFailureError{Err: errors.New("untrusted diagnostic"), Evidence: &tc.evidence}
			if proof := failure.Proof(); proof != nil {
				t.Fatalf("unproven/post-start diagnostic became trusted proof: %+v", proof)
			}
		})
	}
	for _, mode := range []string{"proven", "registration_refused", "finish_refused"} {
		t.Run(mode, func(t *testing.T) {
			o := &startFailureObserver{}
			sentinel := errors.New("durable receipt refused")
			if mode == "registration_refused" {
				o.beforeErr = sentinel
			}
			if mode == "finish_refused" {
				o.finishErr = sentinel
			}
			ctx := fixtureProcessContext(t.Context(), o)
			cmd := exec.CommandContext(ctx, filepath.Join(t.TempDir(), "absent-engine"))
			ConfigureCommand(cmd, EngineTermination)
			err := StartObserved(ctx, cmd)
			if err == nil || cmd.Process != nil {
				t.Fatalf("negative launch fixture unexpectedly started: %v", err)
			}
			var failure *StartFailureError
			if mode != "proven" {
				if errors.As(err, &failure) || !errors.Is(err, sentinel) {
					t.Fatalf("unacknowledged evidence became trusted: %v", err)
				}
				return
			}
			if !slices.Equal(o.trace, []string{"before", "finished"}) || !o.proof.NotStarted || !o.proof.DrainKnown {
				t.Fatalf("wrong launch boundary: trace=%v proof=%+v", o.trace, o.proof)
			}
			if !errors.As(err, &failure) {
				t.Fatalf("acknowledged NotStarted lost typed start failure: %T: %v", err, err)
			}
			p := failure.Evidence
			if p == nil || p.Nonce != o.nonce || p.Nonce == "" || !p.NotStarted || !p.DrainKnown || p.Joined || p.Leader.PID != 0 || len(p.Owned) != 0 {
				t.Fatalf("frozen no-start proof=%+v", p)
			}
			if failure.Err == nil || !errors.Is(err, failure.Err) {
				t.Fatalf("original launch cause lost: %v", err)
			}
			o.proof.NotStarted = false
			if !p.NotStarted {
				t.Fatal("returned proof aliases observer storage")
			}
		})
	}
}

func TestStartFailureTrustedCarrierSurvivesLaunchCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	o := &startFailureObserver{}
	c := &startFailureCollector{observer: o, cancel: cancel}
	ctx = WithProcessEvidenceCollector(fixtureProcessContext(ctx, o), c)
	// An existing executable is never launched: local registration cancels only
	// after durable BeforeStart has acknowledged its nonce.
	cmd := exec.CommandContext(ctx, "/bin/sh", "-c", "exit 99")
	ConfigureCommand(cmd, EngineTermination)
	err := StartObserved(ctx, cmd)
	if !errors.Is(err, context.Canceled) || cmd.Process != nil || !c.proof.NotStarted || !c.proof.DrainKnown || !slices.Equal(o.trace, []string{"before", "finished"}) {
		t.Fatalf("wrong cancellation boundary: trace=%v proof=%+v err=%v", o.trace, c.proof, err)
	}
	if len(c.failures) != 1 {
		t.Fatalf("trusted startup carrier calls=%d, want 1 after cancelled launch", len(c.failures))
	}
	var failure *StartFailureError
	if c.failures[0] != err || !errors.As(c.failures[0], &failure) || !errors.Is(c.failures[0], context.Canceled) {
		t.Fatalf("trusted original cause lost: %v", c.failures[0])
	}
}

func TestRecordNotStartedPreservesCancellationAndRequiresAcknowledgment(t *testing.T) {
	for _, mode := range []string{"accepted", "registration_refused", "finish_refused"} {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			cancel()
			o := &startFailureObserver{}
			refusal := errors.New("evidence refused")
			switch mode {
			case "registration_refused":
				o.beforeErr = refusal
			case "finish_refused":
				o.finishErr = refusal
			}
			ctx = WithProcessObserver(ctx, o)
			err := RecordNotStarted(ctx, ctx.Err())
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("cancellation erased: %v", err)
			}
			var failure *StartFailureError
			if mode != "accepted" {
				if errors.As(err, &failure) || !errors.Is(err, refusal) {
					t.Fatalf("unacknowledged refusal became trusted: %v", err)
				}
				return
			}
			if !errors.As(err, &failure) || failure.Proof() == nil || !o.proof.NotStarted || !o.proof.DrainKnown || !slices.Equal(o.trace, []string{"before", "finished"}) {
				t.Fatalf("missing never-started receipt: trace=%v evidence=%+v err=%v", o.trace, o.proof, err)
			}
		})
	}
}
