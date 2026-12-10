package execproc

import (
	"context"
	"errors"
	"os/exec"
	"testing"
)

type localEvidenceTestCollector struct {
	registered string
	final      *ProcessEvidence
}

func (c *localEvidenceTestCollector) Register(_ context.Context, n string) error {
	c.registered = n
	return nil
}
func (c *localEvidenceTestCollector) Finished(_ context.Context, e ProcessEvidence) error {
	c.final = &e
	return nil
}
func TestLocalCollectorObservesWithoutPretendDurableObserver(t *testing.T) {
	c := new(localEvidenceTestCollector)
	ctx := WithProcessEvidenceCollector(t.Context(), c)
	if HasProcessObserver(ctx) {
		t.Fatal("local collection became durable observer")
	}
	// No probe means refuse before effects, never fabricate positive proof.
	cmd := exec.CommandContext(ctx, "/bin/sh", "-c", "exit 0")
	ConfigureCommand(cmd, EngineTermination)
	if err := StartObserved(ctx, cmd); err == nil || cmd.Process != nil {
		t.Fatal("collector without probe launched")
	}
}
func TestLocalCollectorPreservesDurableBeforeStart(t *testing.T) {
	failure := errors.New("durable launch refused")
	local := new(localEvidenceTestCollector)
	durable := &collectorDurableRefusal{err: failure}
	ctx := WithProcessEvidenceCollector(WithProcessObserver(t.Context(), durable), local)
	sink, ok := processObservationSink(ctx)
	if !ok || !errors.Is(sink.registerLaunch(ctx, "scope"), failure) || !durable.called || local.registered != "" {
		t.Fatal("durable before-start contract weakened")
	}
}

type collectorDurableRefusal struct {
	err    error
	called bool
}

func (c *collectorDurableRefusal) BeforeStart(context.Context, string) error {
	c.called = true
	return c.err
}
func (*collectorDurableRefusal) Started(context.Context, ProcessIdentity) error  { return nil }
func (*collectorDurableRefusal) Finished(context.Context, ProcessEvidence) error { return nil }

func TestLocalCollectorClassificationPreservesWaitDelayProofCause(t *testing.T) {
	original := &ProcessObservationError{Reason: "PROCESS_DRAIN_UNCONFIRMED", Err: errors.New("unconfirmed")}
	err := errors.Join(exec.ErrWaitDelay, original)
	result := classifyResult(t.Context(), t.Context(), 0, 0, newCaptureWriter(64), newCaptureWriter(64), err)
	var retained *ProcessObservationError
	if result.Class == Success || !errors.As(result.Err, &retained) || retained != original {
		t.Fatalf("wait-delay backstop erased proof failure: class=%v err=%v", result.Class, result.Err)
	}
}

func TestLocalCollectorSinkIsNotDurableProcessObserver(t *testing.T) {
	if _, ok := any(observationSink{}).(ProcessObserver); ok {
		t.Fatal("local callback sink falsely implements the durable observer capability")
	}
}

type cancellationAwareCollector struct{ localEvidenceTestCollector }

func (c *cancellationAwareCollector) Register(ctx context.Context, nonce string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return c.localEvidenceTestCollector.Register(ctx, nonce)
}

func TestLocalCollectorRegistersCancelledNoStartAttempt(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	collector := new(cancellationAwareCollector)
	sink := observationSink{local: collector}
	// AC 9: local collection must not mask cmd.Start's truthful not-started
	// result. Durable BeforeStart still receives the original context first.
	if err := sink.registerLaunch(ctx, "unstarted"); err != nil {
		t.Fatalf("local collection masked cancelled launch: %v", err)
	}
	if collector.registered != "unstarted" {
		t.Fatal("missing local launch obligation")
	}
}
