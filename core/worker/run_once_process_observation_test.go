//go:build unix

package worker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/core/executor"
)

func runOnceProcessProof(t *testing.T, workflow, projected, preparation bool, mutate func(executor.RunEvent) executor.RunEvent) (RunObservation, error, *poolEffectBackend, *wfMockEngine, *execproc.ProcessObservationError, error) {
	t.Helper()
	f := newTrustWorkspace(t, false)
	if !workflow {
		f.lease.Workflow = nil
	}
	f.lease.LeaseTimeout = 5 * time.Minute
	raw := &execproc.ProcessObservationError{Reason: "PROCESS_DRAIN_UNCONFIRMED", Err: context.Canceled}
	var proof error = raw
	if projected {
		proof = executor.ProcessObservationFailure(raw)
	}
	backend := &poolEffectBackend{}
	engine := &wfMockEngine{err: proof}
	factory := func(string) (executor.RuntimeEngine, error) { return engine, nil }
	gates := approvingGates()
	w := NewWorkflowRunner(backend, factory, f.provider, gates)
	cause := errors.New("fixture dehydration failure")
	if preparation {
		w.SetDehydrator(&mockDehydrator{err: cause})
	}
	runner := NewRunOnceExecutor(RunOnceConfig{Workflow: w, Reporter: backend, Provisioner: f.provider, EngineFactory: factory, Gates: gates, WrapSink: func(base executor.EventSink) executor.EventSink {
		return &runOnceSinkSpy{base: base, transform: mutate}
	}})
	out, err := runner.RunOnce(t.Context(), RunInput{Lease: *f.lease, Authority: backend, RenewalCadence: 30 * time.Second, NextSequence: 1})
	return out, err, backend, engine, raw, cause
}

func TestRunOnceProcessObservationInspection(t *testing.T) {
	for _, workflow := range []bool{false, true} {
		for _, projected := range []bool{false, true} {
			for _, preparation := range []bool{false, true} {
				if preparation && !workflow {
					continue
				}
				t.Run(fmt.Sprintf("%s/%s/%s", map[bool]string{false: "flat", true: "workflow"}[workflow], map[bool]string{false: "raw", true: "projected"}[projected], map[bool]string{false: "accepted", true: "preparation"}[preparation]), func(t *testing.T) {
					out, err, backend, engine, raw, cause := runOnceProcessProof(t, workflow, projected, preparation, nil)
					trace := backend.trace.snapshot()
					if !errors.Is(err, raw) || engine.executeCalls != 1 || slices.Contains(trace, "complete") {
						t.Fatalf("cause/calls/report lost: out=%+v trace=%v err=%v", out.Terminal, trace, err)
					}
					if preparation {
						var recovery *executor.WorkspaceResultRecoveryError
						if !errors.As(err, &recovery) || !errors.Is(err, cause) || out.Terminal.Attempted {
							t.Fatalf("preparation failed open: %+v %v", out.Terminal, err)
						}
						return
					}
					want := executor.TerminalReportFail
					if workflow {
						want = executor.TerminalReportEscalate
					}
					if !out.Terminal.Confirmed || out.Terminal.Kind != want {
						t.Fatalf("inspection terminal: %+v trace=%v err=%v", out.Terminal, trace, err)
					}
					reports := 0
					for _, call := range trace {
						if call == "fail" || call == "escalate" {
							reports++
						}
					}
					if reports != 1 {
						t.Fatalf("physical terminals: %v", trace)
					}
					terminal := 0
					for _, r := range out.Events {
						if r.Event == nil || r.Event.Kind != "terminal_outcome" {
							continue
						}
						terminal++
						var payload struct {
							Diagnostic *executor.FailureDiagnostic
							Event      executor.EscalationEvent
						}
						if err := json.Unmarshal(r.Event.Payload, &payload); err != nil {
							t.Fatal(err)
						}
						if payload.Diagnostic == nil || payload.Diagnostic.Reason != raw.Reason || !strings.Contains(payload.Diagnostic.Message, "scope=observed_process_tree") {
							t.Fatalf("neutral diagnostic missing: %s", r.Event.Payload)
						}
						if workflow && (payload.Event.Diagnostic == nil || *payload.Event.Diagnostic != *payload.Diagnostic) {
							t.Fatalf("event diagnostic differs: %s", r.Event.Payload)
						}
					}
					if terminal != 1 {
						t.Fatalf("terminal event count=%d", terminal)
					}
				})
			}
		}
	}
}

func TestRunOnceProcessObservationRawDiagnosticRefused(t *testing.T) {
	for _, workflow := range []bool{false, true} {
		for _, change := range []string{"forged", "dropped", "null", "event-forged", "event-dropped"} {
			if !workflow && strings.HasPrefix(change, "event-") {
				continue
			}
			t.Run(fmt.Sprintf("%t/%s", workflow, change), func(t *testing.T) {
				changed := false
				mutate := func(e executor.RunEvent) executor.RunEvent {
					if e.Kind != "terminal_outcome" {
						return e
					}
					changed = true
					var p map[string]json.RawMessage
					if err := json.Unmarshal(e.Payload, &p); err != nil {
						t.Fatal(err)
					}
					switch change {
					case "forged":
						p["Diagnostic"] = json.RawMessage(`{"reason":"forged","message":"forged"}`)
					case "dropped":
						delete(p, "Diagnostic")
					case "null":
						p["Diagnostic"] = json.RawMessage(`null`)
					default:
						var event map[string]json.RawMessage
						if err := json.Unmarshal(p["Event"], &event); err != nil {
							t.Fatal(err)
						}
						if change == "event-dropped" {
							delete(event, "diagnostic")
						} else {
							event["diagnostic"] = json.RawMessage(`{"reason":"forged"}`)
						}
						p["Event"], _ = json.Marshal(event)
					}
					e.Payload, _ = json.Marshal(p)
					return e
				}
				out, err, backend, engine, raw, _ := runOnceProcessProof(t, workflow, false, false, mutate)
				trace := backend.trace.snapshot()
				if !changed || err == nil || !strings.Contains(err.Error(), "terminal event differs from frozen selection") || !errors.Is(err, raw) || out.Terminal.Confirmed || engine.executeCalls != 1 || slices.Contains(trace, "fail") || slices.Contains(trace, "escalate") || slices.Contains(trace, "complete") {
					t.Fatalf("raw diagnostic admitted/repaired: changed=%v terminal=%+v trace=%v err=%v", changed, out.Terminal, trace, err)
				}
			})
		}
	}
}
