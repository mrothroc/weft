package executor

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"syscall"
	"testing"
	"time"
	"wefthq.dev/weft/core/plugin/transport"

	"wefthq.dev/weft/core/gate"
)

func TestMarkUnavailableDiagnostic(t *testing.T) {
	for _, tc := range []struct {
		name       string
		cause      error
		diagnostic string
	}{
		{name: "nil cause"},
		{name: "error cause", cause: errors.New("connection refused"), diagnostic: "connection refused"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var record GateEvaluationRecord
			record.MarkUnavailable(UnavailableDisposition{}, tc.cause)
			if record.Diagnostic != tc.diagnostic {
				t.Fatalf("Diagnostic = %q, want %q", record.Diagnostic, tc.diagnostic)
			}
		})
	}
}

type unavailableTaskSource struct {
	stubTaskSource
	beforeFail               func()
	records                  []GateEvaluationRecord
	recordErr                error
	failCalls, escalateCalls int
}

func (s *unavailableTaskSource) RecordGateEvaluation(_ context.Context, record GateEvaluationRecord) error {
	if s.recordErr != nil {
		return s.recordErr
	}
	s.records = append(s.records, record)
	return nil
}
func (s *unavailableTaskSource) Fail(ctx context.Context, token, reason string) error {
	if s.beforeFail != nil {
		s.beforeFail()
	}
	s.failCalls++
	return s.stubTaskSource.Fail(ctx, token, reason)
}
func (s *unavailableTaskSource) Escalate(ctx context.Context, token string, event EscalationEvent) error {
	s.escalateCalls++
	if len(s.records) != 1 {
		return errors.New("escalated before audit")
	}
	return s.stubTaskSource.Escalate(ctx, token, event)
}

func TestRunnerRuntimeUnavailableClasses(t *testing.T) {
	for _, class := range []gate.UnavailabilityClass{gate.UnavailabilityUnresolved, gate.UnavailabilityUnavailable} {
		t.Run(string(class), func(t *testing.T) {
			source := &unavailableTaskSource{}
			prov := &stubProvisioner{}
			lease := newTestLease()
			lease.RequiredEngine, lease.Contract.Model = "engine", "model"
			cause := &gate.EvaluationError{Reason: "transport_failure", Class: class, Err: errors.New("gate first: connection refused")}
			rt := NewRunnerRuntime(lease, prov, &stubEngine{}, &stubGateRunner{err: cause}, source)
			if err := rt.Run(context.Background()); !isHandledOutcome(err) {
				t.Fatal(err)
			}
			if len(source.records) != 1 {
				t.Fatalf("class %s: records=%+v, want exactly one", class, source.records)
			}
			record := source.records[0]
			if record.Outcome != "unavailable" || record.PolicyAction != "escalate" || record.UnavailabilityClass != class || record.UnavailableReason != "transport_failure" || record.Passed {
				t.Fatalf("class %s: incorrect disposition %+v", class, record)
			}
			if record.SchemaVersion != 1 || record.EvaluationID == "" || record.TaskID != lease.TaskID || record.Engine != "engine" || record.Model != "model" || record.Attempt != 1 || record.FromState != "gate" || record.ToState != "accept" || record.GateName != "structural,behavioral" || record.Diagnostic != cause.Error() {
				t.Fatalf("class %s: incorrect identity %+v", class, record)
			}
			if source.escalateCalls != 1 || source.failCalls != 0 || source.completed || prov.cleanedUp {
				t.Fatalf("class %s: escalation=%d fail=%d complete=%v cleanup=%v", class, source.escalateCalls, source.failCalls, source.completed, prov.cleanedUp)
			}
			event := source.lastEscalation
			if event.Reason != "GATE_UNAVAILABLE" || event.Metadata["unavailability_class"] != string(class) || event.Metadata["evaluation_id"] != record.EvaluationID || event.Metadata["worktree_path"] != "/tmp/workspace" {
				t.Fatalf("class %s: event=%+v", class, event)
			}
			// RunnerRuntime's escalation event records the engine and model,
			// so a redispatch can put them back on the lease.
			if got := event.Metadata["engine"]; got != lease.RequiredEngine {
				t.Fatalf("class %s: metadata engine = %q, want %q (metadata %v)", class, got, lease.RequiredEngine, event.Metadata)
			}
			if got := event.Metadata["model"]; got != lease.Contract.Model {
				t.Fatalf("class %s: metadata model = %q, want %q (metadata %v)", class, got, lease.Contract.Model, event.Metadata)
			}
		})
	}
}

func TestRunnerRuntimeUnavailableAuditRecovery(t *testing.T) {
	for _, missing := range []bool{true, false} {
		t.Run(map[bool]string{true: "absent", false: "delivery_failure"}[missing], func(t *testing.T) {
			recorder := &unavailableTaskSource{recordErr: errors.New("disk unavailable")}
			var source TaskSource = recorder
			if missing {
				source = &recorder.stubTaskSource
			}
			prov := &stubProvisioner{}
			rt := NewRunnerRuntime(newTestLease(), prov, &stubEngine{}, &stubGateRunner{err: &gate.EvaluationError{Reason: "transport_failure"}}, source)
			err := rt.Run(context.Background())
			var recovery *GateEvaluationRecoveryError
			if !errors.As(err, &recovery) {
				t.Fatalf("expected typed audit recovery error, got %v", err)
			}
			if recorder.failed || recorder.escalated || recorder.completed || prov.cleanedUp {
				t.Fatalf("recovery mutated lifecycle or workspace: %+v cleanup=%v", recorder, prov.cleanedUp)
			}
		})
	}
}

func TestRunnerRuntimeIneligibleGateError(t *testing.T) {
	source := &unavailableTaskSource{}
	prov := &stubProvisioner{}
	rt := NewRunnerRuntime(newTestLease(), prov, &stubEngine{}, &stubGateRunner{err: errors.New("malformed evidence")}, source)
	if err := rt.Run(context.Background()); !isHandledOutcome(err) {
		t.Fatal(err)
	}
	if source.failCalls != 1 || source.escalateCalls != 0 || len(source.records) != 1 || !prov.cleanedUp {
		t.Fatalf("fail=%d escalate=%d records=%v cleanup=%v", source.failCalls, source.escalateCalls, source.records, prov.cleanedUp)
	}
}

func TestRunnerRuntimeUnavailableRetryExhaustion(t *testing.T) {
	source := &unavailableTaskSource{}
	prov := &stubProvisioner{}
	rt := NewRunnerRuntime(newTestLease(), prov, &stubEngine{}, &stubGateRunner{err: context.DeadlineExceeded}, source)
	rt.retryWaitFunc = func(context.Context, time.Duration) error { return nil }
	if err := rt.Run(context.Background()); !isHandledOutcome(err) {
		t.Fatal(err)
	}
	if len(source.records) != 1 || source.records[0].UnavailableReason != "evaluation_deadline" || source.records[0].UnavailabilityClass != gate.UnavailabilityUnavailable || source.records[0].PolicyAction != "escalate" {
		t.Fatalf("class unavailable: deadline disposition=%+v", source.records)
	}
	if source.failCalls != 0 || source.escalateCalls != 1 || prov.cleanedUp {
		t.Fatalf("fail=%d escalate=%d cleanup=%v", source.failCalls, source.escalateCalls, prov.cleanedUp)
	}
}

func TestRunnerRuntimeGateErrorAudit(t *testing.T) {
	for _, tc := range []struct {
		name   string
		cause  error
		reason string
	}{{"malformed", &transport.ProtocolError{Code: "INVALID_PARAMS", Message: "script_path required", Details: map[string]any{"error_kind": "malformed_evidence"}}, "GATE_ERROR: "}, {"raw_crash", syscall.EPIPE, "PLUGIN_CRASH: "}} {
		t.Run(tc.name, func(t *testing.T) {
			source := &unavailableTaskSource{}
			source.beforeFail = func() {
				if len(source.records) != 1 {
					t.Errorf("Fail preceded audit: records=%d", len(source.records))
				}
			}
			prov := &stubProvisioner{}
			lease := newTestLease()
			lease.RequiredEngine = "engine"
			lease.Contract.Model = "model"
			rt := NewRunnerRuntime(lease, prov, &stubEngine{}, &stubGateRunner{err: tc.cause}, source)
			metrics := NewInMemoryCollector()
			rt.WithMetrics(metrics)
			err := rt.Run(context.Background())
			if !isHandledOutcome(err) || source.failCalls != 1 || !strings.HasPrefix(source.failReason, tc.reason) || source.escalateCalls != 0 {
				t.Errorf("reason=%q err=%v fail=%d escalate=%d", source.failReason, err, source.failCalls, source.escalateCalls)
			}
			aggregate, _ := metrics.Aggregate(context.Background())
			if aggregate.TotalEvaluations != 0 || len(rt.GateHistory()) != 0 || rt.buildMetrics().Disposition != "" {
				t.Error("error produced a verdict/omega metric")
			}
			if len(source.records) != 1 {
				t.Fatalf("gate error rows=%d, want 1", len(source.records))
			}
			record := source.records[0]
			raw, _ := json.Marshal(record)
			var fields map[string]any
			_ = json.Unmarshal(raw, &fields)
			if record.Outcome != "error" || record.Passed || record.Diagnostic != tc.cause.Error() || record.Engine != "engine" || record.Model != "model" || record.Attempt != 1 || record.GateName != "structural,behavioral" || record.FromState != "gate" || record.ToState != "accept" || record.EvaluationID == "" || record.PolicyAction != "none" || len(record.Violations) != 0 {
				t.Fatalf("record=%s", raw)
			}
			if tc.name == "malformed" && fields["error_class"] != "malformed_evidence" {
				t.Fatalf("class lost: %s", raw)
			}
		})
	}
}

func TestRunnerRuntimeErrorAuditRecovery(t *testing.T) {
	for _, mode := range []string{"missing", "refused", "wrapped_progress"} {
		t.Run(mode, func(t *testing.T) {
			source := &unavailableTaskSource{recordErr: errors.New("audit refused")}
			var reporter TaskSource = source
			if mode == "missing" {
				reporter = &source.stubTaskSource
			}
			if mode == "wrapped_progress" {
				source.recordErr = &ProgressReportError{}
			}
			prov := &stubProvisioner{}
			lease := newTestLease()
			cp := newMockCheckpointStore()
			cp.checkpoints[lease.TaskID] = &GateCheckpoint{TaskID: lease.TaskID}
			rt := NewRunnerRuntime(lease, prov, &stubEngine{}, &stubGateRunner{err: errors.New("invalid result")}, reporter)
			rt.SetCheckpointStore(cp)
			err := rt.Run(context.Background())
			var recovery *GateEvaluationRecoveryError
			if !errors.As(err, &recovery) || source.failed || source.completed || source.escalated || prov.cleanedUp || cp.deleteCount != 0 || cp.get(lease.TaskID) == nil {
				t.Fatalf("err=%v fail=%v complete=%v escalate=%v cleanup=%v deletes=%d", err, source.failed, source.completed, source.escalated, prov.cleanedUp, cp.deleteCount)
			}
		})
	}
}

func TestRunnerRuntimeGateErrorFailRefused(t *testing.T) {
	source := &unavailableTaskSource{stubTaskSource: stubTaskSource{failErr: errors.New("terminal fail refused")}}
	lease := newTestLease()
	prov := &stubProvisioner{}
	cp := newMockCheckpointStore()
	cp.checkpoints[lease.TaskID] = &GateCheckpoint{TaskID: lease.TaskID}
	rt := NewRunnerRuntime(lease, prov, &stubEngine{}, &stubGateRunner{err: errors.New("invalid result")}, source)
	rt.SetCheckpointStore(cp)
	err := rt.Run(context.Background())
	var refusal *TerminalReportError
	if !errors.As(err, &refusal) || !errors.Is(err, source.failErr) || len(source.records) != 1 || source.failCalls != 1 || source.escalateCalls != 0 || prov.cleanedUp || cp.deleteCount != 0 || cp.get(lease.TaskID) == nil {
		t.Fatalf("refusal lost: err=%v records=%v fail=%d cleanup=%v", err, source.records, source.failCalls, prov.cleanedUp)
	}
}
