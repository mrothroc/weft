package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
	"wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/internal/daemon/dispatch"
)

type dispatchResultFaultWriter struct {
	bytes.Buffer
	fault error
}

func (w *dispatchResultFaultWriter) Write(p []byte) (int, error) {
	if bytes.HasPrefix(p, []byte("result=")) {
		return 0, w.fault
	}
	return w.Buffer.Write(p)
}

func dispatchCompletedFixture() dispatch.DispatchOutcome {
	return dispatch.DispatchOutcome{
		RunID: "fixture-run",
		Observation: &worker.RunObservation{Mode: "no-workflow", GateNames: []string{"fixture_check"}, Terminal: executor.TerminalReceipt{
			Kind: executor.TerminalReportComplete, Attempted: true, Confirmed: true,
		}},
		Result: &dispatch.ResultReference{RepositoryLocator: "fixture-repository", RefName: "refs/heads/fixture", BaseCommit: "fixture-base", HeadCommit: "fixture-head"},
	}
}

func TestDispatchFinalOutputFailure(t *testing.T) {
	fault := errors.New("fixture result output failed")
	out := &dispatchResultFaultWriter{fault: fault}
	err := renderDispatchOutcome(out, dispatchCompletedFixture(), nil)
	var coded *DispatchExitError
	if !errors.As(err, &coded) || coded.Code != 2 || !errors.Is(err, fault) {
		t.Fatalf("result output failure was hidden: %v", err)
	}
	if cliTerminalCount(out.String()) != 1 || !strings.Contains(out.String(), "outcome=infrastructure_error exit_code=2") || strings.Contains(out.String(), "outcome=completed") {
		t.Errorf("primary outcome contradicts failed result delivery:\n%s", out.String())
	}
	if !strings.Contains(out.String(), "provider_terminal=confirmed") {
		t.Error("presentation failure hid provider confirmation")
	}
}

func TestDispatchNoWorkflowDisclosure(t *testing.T) {
	for _, roster := range [][]string{nil, {"fixture_check"}} {
		result := dispatchCompletedFixture()
		result.Observation.GateNames = roster
		var out bytes.Buffer
		if err := renderDispatchOutcome(&out, result, nil); err != nil {
			t.Fatal(err)
		}
		wantRoster := "gates=[]"
		if len(roster) != 0 {
			wantRoster = "gates=[\"fixture_check\"]"
		}
		if !strings.Contains(out.String(), "mode=\"no-workflow\"") || !strings.Contains(out.String(), wantRoster) {
			t.Errorf("missing true workflow absence/actual roster:\n%s", out.String())
		}
	}
}

func TestDispatchGateErrorClass(t *testing.T) {
	g := executor.GateEvaluationRecord{GateName: "fixture_check", Outcome: "error", ErrorClass: "fixture_malformed_response", PolicyAction: "fail", Diagnostic: "fixture diagnostic\n\x1b[31m", Violations: []gate.Violation{{Type: "standalone_check_verdict", Description: "fixture finding\n\x1b[31m", Severity: "ERROR"}}}
	payload, err := json.Marshal(g)
	if err != nil {
		t.Fatal(err)
	}
	text, err := dispatchEventText(dispatchDisplayEvent{event: executor.RunEvent{Kind: "gate_evaluation", Payload: payload}, confirmed: false})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"fixture_malformed_response", "audit=unconfirmed", "no_verdict=true", "standalone_check_verdict", `\n\x1b[31m`} {
		if !strings.Contains(text, want) {
			t.Errorf("gate error output missing %q:\n%s", want, text)
		}
	}
	if strings.ContainsRune(text, '\x1b') || strings.Contains(text, "outcome=passed") {
		t.Errorf("gate failure/control characters were misrepresented: %q", text)
	}
}

type dispatchDisplayBase struct {
	calls int
	ctx   context.Context
	err   error
}

func (s *dispatchDisplayBase) Deliver(ctx context.Context, e executor.RunEvent) (executor.EventReceipt, error) {
	s.calls++
	s.ctx = ctx
	return executor.EventReceipt{EventID: e.EventID, Sequence: e.Sequence, Accepted: s.err == nil, Guarantee: "fixture", Event: &e}, s.err
}

func dispatchDisplayFixtureEvent() executor.RunEvent {
	return executor.RunEvent{SchemaVersion: 1, RunID: "fixture-run", Attempt: 1, EventID: "fixture-event", Producer: "fixture", Sequence: 1, LeaseGeneration: "fixture-generation", Kind: "state_ack", Timestamp: time.Now().UTC(), EvidenceLevel: "fixture", Durability: "required", Payload: json.RawMessage(`{"state":"fixture"}`)}
}

type dispatchBrokenWriter struct{ short bool }

func (w dispatchBrokenWriter) Write([]byte) (int, error) {
	if w.short {
		return 0, nil
	}
	return 0, io.ErrClosedPipe
}

func TestDispatchDisplayFailurePreservesSink(t *testing.T) {
	for _, tc := range []struct {
		name  string
		short bool
	}{
		{name: "closed-pipe"},
		{name: "short-write", short: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			display, err := newDispatchOutput(ctx, dispatchBrokenWriter{short: tc.short}, cancel)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = display.Close() }()
			base := &dispatchDisplayBase{}
			event := dispatchDisplayFixtureEvent()
			receipt, err := display.wrap(base).Deliver(ctx, event)
			display.finish()
			if err != nil || base.calls != 1 || base.ctx != ctx || executor.ValidateEventReceipt(event, receipt) != nil {
				t.Fatalf("display changed original sink acknowledgment: %+v %v calls=%d", receipt, err, base.calls)
			}
			want := io.ErrClosedPipe
			if tc.short {
				want = io.ErrShortWrite
			}
			if !errors.Is(display.failure(), want) || ctx.Err() != context.Canceled {
				t.Fatalf("display failure did not cancel invocation: %v %v", display.failure(), ctx.Err())
			}
		})
	}
}

type dispatchPausedWriter struct {
	bytes.Buffer
	once             sync.Once
	entered, release chan struct{}
}

func (w *dispatchPausedWriter) Write(p []byte) (int, error) {
	w.once.Do(func() { close(w.entered) })
	<-w.release
	return w.Buffer.Write(p)
}

func TestDispatchDisplayQueueSaturation(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	out := &dispatchPausedWriter{entered: make(chan struct{}), release: make(chan struct{})}
	display, err := newDispatchOutput(ctx, out, cancel)
	if err != nil {
		t.Fatal(err)
	}
	var finishOnce sync.Once
	finish := func() { finishOnce.Do(func() { close(out.release); display.finish() }) }
	defer func() { finish(); _ = display.Close() }()
	base := &dispatchDisplayBase{}
	sink := display.wrap(base)
	event := dispatchDisplayFixtureEvent()
	first, err := sink.Deliver(ctx, event)
	if err != nil || executor.ValidateEventReceipt(event, first) != nil {
		t.Fatal("fixture acknowledgment failed")
	}
	select {
	case <-out.entered:
	case <-time.After(time.Second):
		t.Fatal("display did not enter blocked writer")
	}
	const rejected = 3
	for i := 0; i < cap(display.events)+rejected; i++ {
		got, err := sink.Deliver(ctx, event)
		if err != nil || !reflect.DeepEqual(got, first) {
			t.Fatal("saturation rewrote provider receipt")
		}
	}
	if base.calls != cap(display.events)+rejected+1 || display.failure() == nil || ctx.Err() != context.Canceled {
		t.Fatalf("saturation lost events silently: calls=%d error=%v context=%v", base.calls, display.failure(), ctx.Err())
	}
	finish()
	if shown := strings.Count(out.String(), "state="); shown != 1 {
		t.Fatalf("barrier must allow exactly one displayed event, got %d", shown)
	}
	assertDispatchDroppedOutcome(t, display, &out.Buffer, base.calls)
}

func TestDispatchDisplayFreezeFailureDropped(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var out bytes.Buffer
	display, err := newDispatchOutput(ctx, &out, cancel)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = display.Close() }()
	base := &dispatchDisplayBase{}
	event := dispatchDisplayFixtureEvent()
	event.Extensions = map[string]json.RawMessage{"invalid": json.RawMessage(`{`)}
	receipt, err := display.wrap(base).Deliver(ctx, event)
	display.finish()
	if err != nil || base.calls != 1 || !receipt.Accepted || display.failure() == nil || ctx.Err() != context.Canceled {
		t.Fatalf("freeze failure changed receipt or did not cancel: receipt=%+v err=%v calls=%d display=%v ctx=%v", receipt, err, base.calls, display.failure(), ctx.Err())
	}
	assertDispatchDroppedOutcome(t, display, &out, base.calls)
}

func assertDispatchDroppedOutcome(t *testing.T, display *dispatchOutput, out *bytes.Buffer, total int) {
	t.Helper()
	shown := strings.Count(out.String(), "state=")
	err := renderDispatchOutcome(dispatchFinalWriter{display}, dispatch.DispatchOutcome{}, context.Canceled)
	var exit *DispatchExitError
	if !errors.As(err, &exit) || exit.Code != 130 {
		t.Fatalf("terminal outcome changed: %v", err)
	}
	want := fmt.Sprintf(" dropped_live_events=%d display=truncated\n", total-shown)
	if strings.Count(out.String(), "outcome=") != 1 || !strings.Contains(out.String(), want) {
		t.Fatalf("dropped count must equal total=%d minus shown=%d; want %q in %q", total, shown, want, out.String())
	}
}
