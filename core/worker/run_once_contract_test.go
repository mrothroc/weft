//go:build unix

package worker

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
)

type lossContractSink struct {
	afterLoss *atomic.Bool
	writes    atomic.Int32
}

func (s *lossContractSink) Deliver(_ context.Context, e executor.RunEvent) (executor.EventReceipt, error) {
	if s.afterLoss.Load() {
		s.writes.Add(1)
	}
	return executor.EventReceipt{EventID: e.EventID, Sequence: e.Sequence, Accepted: true, Guarantee: "local-observation-only"}, nil
}
func TestRunOnceLeaseLossNoWrite(t *testing.T) {
	lease := terminalLease()
	lease.Workflow = nil
	lease.LeaseTimeout = 5 * time.Minute
	var lost atomic.Bool
	sink := &lossContractSink{afterLoss: &lost}
	engine := workerRuntimeEngineFunc(func(ctx context.Context, _ executor.TaskLease, _ *executor.Workspace) (gate.StageOutput, error) {
		h := ctx.Value(leaseHandleKey{}).(*LeaseHandle)
		h.Lose(executor.LeaseLossOwnerMismatch, errors.New("authority revoked"))
		lost.Store(true)
		if ctx.Err() == nil {
			t.Error("loss did not cancel direct seam execution")
		}
		s := executor.RunEventSessionFromContext(ctx)
		// A detached caller cannot escape captured loss or append a report.
		_, _ = s.Deliver(context.WithoutCancel(ctx), executor.RunEvent{Kind: "progress", Payload: json.RawMessage(`{"percent":90}`)})
		return gate.StageOutput{}, nil
	})
	backend := &poolEffectBackend{}
	run := NewRunOnceExecutor(RunOnceConfig{Reporter: backend, Sink: sink, Provisioner: &wfMockProvisioner{rootDir: t.TempDir()}, EngineFactory: func(string) (executor.RuntimeEngine, error) { return engine, nil }, Gates: workerAcceptingGateRunner{}})
	_, err := run.RunOnce(t.Context(), RunInput{Lease: *lease, Authority: backend, NextSequence: 1, RenewalCadence: 30 * time.Second, ResultExpectation: "observational"})
	if !errors.Is(err, executor.ErrLeaseLost) || !lost.Load() {
		t.Fatalf("direct seam lost cancellation: %v", err)
	}
	if sink.writes.Load() != 0 {
		t.Fatalf("write followed captured lease loss: %d", sink.writes.Load())
	}
}
func TestRunOnceRequiredSinkFailure(t *testing.T) {
	for _, kind := range []string{"gate_evaluation", "terminal_outcome"} {
		t.Run(kind, func(t *testing.T) {
			b, observation, events, err := runOnceFlatFixture(t, "", nil, kind)
			var failure *executor.SinkDeliveryError
			if !errors.As(err, &failure) || failure.Kind != kind || failure.Durability != "required" {
				t.Fatalf("required sink error swallowed or untyped: kind=%s err=%v", kind, err)
			}
			if len(b.results) != 0 || observation.Terminal.Confirmed {
				t.Fatal("required failure admitted completion")
			}
			failed := false
			for _, e := range events {
				if failed && (e.Kind == "progress" || e.Kind == "state_ack" || e.Kind == "gate_evaluation" || e.Kind == "terminal_outcome" || e.Kind == "checkpoint_save") {
					t.Fatalf("workflow effect after required failure: %s", e.Kind)
				}
				if e.Kind == kind {
					failed = true
				}
			}
			if !failed {
				t.Fatal("required failure boundary was not exercised")
			}
		})
	}
}
func TestRunOnceBestEffortFailureLogged(t *testing.T) {
	var log bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&log, nil)))
	defer slog.SetDefault(previous)
	b, observation, _, err := runOnceFlatFixture(t, "", nil, "placement")
	if err != nil || len(b.results) != 1 || !observation.Terminal.Confirmed {
		t.Fatalf("best-effort failure stopped run: %v", err)
	}
	if !strings.Contains(log.String(), "run event diagnostic delivery failed") || !strings.Contains(log.String(), "kind=placement") {
		t.Fatal("best-effort failure was not logged")
	}
}
func TestRunOnceTelemetryThroughSink(t *testing.T) {
	_, observation, events, err := runOnceFlatFixture(t, "", nil, "")
	if err != nil {
		t.Fatal(err)
	}
	found := map[string]bool{}
	for _, e := range events {
		if e.Kind == "placement" || e.Kind == "dispatch_to_start_latency" {
			var facts struct {
				Placement    string    `json:"placement"`
				DispatchedAt time.Time `json:"dispatched_at"`
				Start        time.Time `json:"run_started_at"`
				Scope        string    `json:"start_scope"`
				Latency      int64     `json:"latency_ns"`
			}
			if err := json.Unmarshal(e.Payload, &facts); err != nil {
				t.Fatal(err)
			}
			if facts.Placement != "pool" || facts.DispatchedAt.IsZero() || facts.Start != observation.RunStartedAt || facts.Scope != "invocation" || facts.Latency != facts.Start.Sub(facts.DispatchedAt).Nanoseconds() {
				t.Fatalf("incorrect invocation telemetry: %s", e.Payload)
			}
			found[e.Kind] = true
		}
	}
	if !found["placement"] || !found["dispatch_to_start_latency"] {
		t.Fatalf("missing sink telemetry: %v", found)
	}
}
