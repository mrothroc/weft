package conformancetest

import (
	"bytes"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/daemonproto"
)

// RunScheduler exercises negotiated acquisition effects and conditional cleanup.
// Providers opt in; every selected case and fixture port is mandatory.
func RunScheduler(t *testing.T, factory SchedulerFactory) {
	t.Helper()
	RunSchedulerWire(t)
	t.Run("scheduler-stale-terminal", func(t *testing.T) {
		for _, kind := range []string{"complete", "fail", "escalate"} {
			t.Run(kind, func(t *testing.T) {
				f := schedulerFixture(t, factory)
				a := schedulerLease(t, f)
				schedulerSession(t, f, a.Acquisition)
				request := schedulerCommand(t, a.Acquisition, schedulerTerminal(kind, a.Item.Key), "stale-terminal")
				b, err := f.Replace(t.Context(), a.Acquisition)
				if err != nil {
					t.Fatal(err)
				}
				schedulerSession(t, f, b.Acquisition)
				before := schedulerSnapshot(t, f)
				_, err = schedulerInvoke(t, f, daemonproto.MethodSchedulerLifecycleApply, request)
				schedulerFenced(t, err, a.Acquisition)
				if !bytes.Equal(before, schedulerSnapshot(t, f)) {
					t.Fatal("stale terminal changed successor")
				}
			})
		}
	})
	t.Run("scheduler-buffered-progress", func(t *testing.T) {
		f := schedulerFixture(t, factory)
		a := schedulerLease(t, f)
		schedulerSession(t, f, a.Acquisition)
		n, notes := 63, "buffered predecessor progress"
		request := schedulerCommand(t, a.Acquisition, daemonproto.SchedulerLifecycleCommand{Kind: "progress", Percentage: &n, Notes: &notes}, "buffered")
		// Freeze original wire bytes before replacement, then deliver them late.
		raw, err := json.Marshal(request)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = f.Replace(t.Context(), a.Acquisition); err != nil {
			t.Fatal(err)
		}
		before := schedulerSnapshot(t, f)
		_, err = f.Invoke(t.Context(), daemonproto.MethodSchedulerLifecycleApply, raw)
		schedulerFenced(t, err, a.Acquisition)
		if !bytes.Equal(before, schedulerSnapshot(t, f)) {
			t.Fatal("buffered progress changed successor")
		}
	})
	t.Run("scheduler-rollback-barrier", func(t *testing.T) {
		for _, phase := range []SchedulerFailurePhase{SchedulerFailureHydrate, SchedulerFailureEncode} {
			t.Run(string(phase), func(t *testing.T) {
				f := schedulerFixture(t, factory)
				var before json.RawMessage
				var predecessor daemonproto.SchedulerAcquisition
				offset := -1
				err := f.FailNextLease(t.Context(), phase, func(a daemonproto.SchedulerAcquisition) error {
					predecessor = a
					b, e := f.Replace(t.Context(), a)
					if e != nil {
						return e
					}
					schedulerSession(t, f, b.Acquisition)
					before = schedulerSnapshot(t, f)
					effects, e := f.QueueEffects(t.Context())
					offset = len(effects)
					return e
				})
				if err != nil {
					t.Fatal(err)
				}
				_, err = schedulerInvoke(t, f, daemonproto.MethodSchedulerLease, daemonproto.SchedulerLeaseParams{Version: 1})
				if err == nil || offset < 0 {
					t.Fatal("rollback failure/barrier was not exercised")
				}
				if !bytes.Equal(before, schedulerSnapshot(t, f)) {
					t.Fatal("rollback changed successor")
				}
				effects, e := f.QueueEffects(t.Context())
				if e != nil {
					t.Fatal(e)
				}
				if len(effects) != offset+1 || effects[offset].Operation != daemonproto.MethodSchedulerNack || effects[offset].Acquisition != predecessor {
					t.Fatal("rollback did not conditionally Nack captured predecessor")
				}
			})
		}
	})
	t.Run("scheduler-positive-control", func(t *testing.T) {
		for _, kind := range []string{"complete", "fail", "escalate"} {
			t.Run(kind, func(t *testing.T) {
				f := schedulerFixture(t, factory)
				contractRaw := schedulerMustInvoke(t, f, daemonproto.MethodSchedulerLifecycleContract, daemonproto.DispatchLifecycleContractParams{Version: 1})
				contract, err := daemonproto.DecodeSchedulerLifecycleContractResult(contractRaw)
				if err != nil {
					t.Fatal(err)
				}
				a := schedulerLease(t, f)
				if a.Acquisition.ProviderNamespace != contract.ProviderNamespace {
					t.Fatal("lease namespace differs from contract")
				}
				schedulerMustInvoke(t, f, daemonproto.MethodSchedulerExtend, daemonproto.SchedulerExtendParams{Version: 1, Acquisition: a.Acquisition, By: time.Second})
				schedulerSession(t, f, a.Acquisition)
				record := executor.GateEvaluationRecord{SchemaVersion: executor.GateEvaluationSchemaVersion, Effort: "high", EvaluationID: "evaluation", TaskID: a.Item.Key, GateName: "fixture", Outcome: executor.GateEvaluationOutcomePassed, PolicyAction: "none", Attempt: 1, Passed: true}
				schedulerMustInvoke(t, f, daemonproto.MethodSchedulerLifecycleApply, schedulerCommand(t, a.Acquisition, daemonproto.SchedulerLifecycleCommand{Kind: "gate_evaluation", Record: &record}, "positive-gate"))
				before := schedulerSnapshot(t, f)
				n, notes := 42, "current progress"
				request := schedulerCommand(t, a.Acquisition, daemonproto.SchedulerLifecycleCommand{Kind: "progress", Percentage: &n, Notes: &notes}, "positive-progress")
				first := schedulerMustInvoke(t, f, daemonproto.MethodSchedulerLifecycleApply, request)
				after := schedulerSnapshot(t, f)
				if bytes.Equal(before, after) {
					t.Fatal("current progress was not observed")
				}
				replay := schedulerMustInvoke(t, f, daemonproto.MethodSchedulerLifecycleApply, request)
				if !bytes.Equal(first, replay) || !bytes.Equal(after, schedulerSnapshot(t, f)) {
					t.Fatal("effect replay changed receipt or state")
				}
				schedulerMustInvoke(t, f, daemonproto.MethodSchedulerLifecycleApply, schedulerCommand(t, a.Acquisition, schedulerTerminal(kind, a.Item.Key), "positive-terminal"))
				if bytes.Equal(after, schedulerSnapshot(t, f)) {
					t.Fatal("current terminal was not observed")
				}
			})
		}
	})
	t.Run("scheduler-lease-loss", func(t *testing.T) {
		f := schedulerFixture(t, factory)
		a := schedulerLease(t, f)
		schedulerMustInvoke(t, f, daemonproto.MethodSchedulerLeaseLost, daemonproto.SchedulerLeaseLostParams{Version: 1, Acquisition: a.Acquisition, Reason: string(executor.LeaseLossCancelled)})
	})
}
func schedulerFixture(t *testing.T, factory SchedulerFactory) SchedulerFixture {
	t.Helper()
	f := factory(t)
	if f.Invoke == nil || f.Replace == nil || f.Snapshot == nil || f.FailNextLease == nil || f.QueueEffects == nil {
		t.Fatal("incomplete scheduler fixture")
	}
	return f
}
func schedulerInvoke(t *testing.T, f SchedulerFixture, method string, p any) (json.RawMessage, error) {
	t.Helper()
	raw, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	request, err := daemonproto.DecodeSchedulerLifecycleRequest(method, raw)
	if err != nil {
		t.Fatal(err)
	}
	out, err := f.Invoke(t.Context(), method, raw)
	if err == nil {
		_, err = daemonproto.DecodeSchedulerLifecycleResponse(method, request, out)
	}
	return out, err
}
func schedulerMustInvoke(t *testing.T, f SchedulerFixture, method string, p any) json.RawMessage {
	t.Helper()
	out, err := schedulerInvoke(t, f, method, p)
	if err != nil {
		t.Fatalf("scheduler method %s: %v", method, err)
	}
	return out
}
func schedulerLease(t *testing.T, f SchedulerFixture) daemonproto.SchedulerWorkLease {
	t.Helper()
	raw := schedulerMustInvoke(t, f, daemonproto.MethodSchedulerLease, daemonproto.SchedulerLeaseParams{Version: 1})
	out, err := daemonproto.DecodeSchedulerWorkLease(raw)
	if err != nil {
		t.Fatal(err)
	}
	return out
}
func schedulerCommand(t *testing.T, a daemonproto.SchedulerAcquisition, c daemonproto.SchedulerLifecycleCommand, id string) daemonproto.SchedulerLifecycleApplyParams {
	t.Helper()
	d, err := daemonproto.SchedulerLifecycleCommandDigest(a, c)
	if err != nil {
		t.Fatal(err)
	}
	return daemonproto.SchedulerLifecycleApplyParams{Version: 1, Acquisition: a, EffectID: id, CommandDigest: d, Command: c}
}
func schedulerSession(t *testing.T, f SchedulerFixture, a daemonproto.SchedulerAcquisition) {
	t.Helper()
	name := "fixture"
	schedulerMustInvoke(t, f, daemonproto.MethodSchedulerLifecycleApply, schedulerCommand(t, a, daemonproto.SchedulerLifecycleCommand{Kind: "session_begin", ExecutorName: &name}, "session-"+a.Lease.Generation))
}
func schedulerSnapshot(t *testing.T, f SchedulerFixture) json.RawMessage {
	t.Helper()
	raw, err := f.Snapshot(t.Context())
	if err != nil || !json.Valid(raw) {
		t.Fatalf("invalid scheduler observation: %v", err)
	}
	return append(json.RawMessage(nil), raw...)
}
func schedulerFenced(t *testing.T, err error, a daemonproto.SchedulerAcquisition) {
	t.Helper()
	var fenced *daemonproto.SchedulerAcquisitionFencedError
	if !errors.As(daemonproto.DecodeSchedulerAcquisitionFencingError(err, a), &fenced) {
		t.Fatalf("stale acquisition did not return validated fencing evidence: %v", err)
	}
}
func schedulerTerminal(kind, task string) daemonproto.SchedulerLifecycleCommand {
	value := "terminal"
	switch kind {
	case "complete":
		return daemonproto.SchedulerLifecycleCommand{Kind: kind, Summary: &value}
	case "fail":
		return daemonproto.SchedulerLifecycleCommand{Kind: kind, Reason: &value}
	default:
		return daemonproto.SchedulerLifecycleCommand{Kind: "escalate", Event: &executor.EscalationEvent{TaskID: task, Question: value}}
	}
}
