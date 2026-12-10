package executor

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"testing"

	"github.com/google/uuid"
	"wefthq.dev/weft/core/gate"
)

func TestRunnerRuntimeAggregateVerdictAudit(t *testing.T) {
	for _, names := range [][]string{{"first", "unattempted"}} {
		t.Run(fmt.Sprint(names), func(t *testing.T) {
			f := newRunnerContractFixture(t)
			f.lease.Contract.GateNames = names
			f.lease.Contract.RevisionBudget = 1
			rejected := &gate.RunResult{Accepted: false, GateFamilyName: "first", Results: []gate.GateResult{{GateName: "first", Passed: false}}, Violations: []gate.Violation{{Type: "quality", Description: "retain all evidence"}}}
			f.gates.fn = func(_ context.Context, call int) (*gate.RunResult, error) {
				if call == 1 {
					return rejected, nil
				}
				return &gate.RunResult{Accepted: true}, nil
			}
			metrics := NewInMemoryCollector()
			if err := f.runtime(false, nil).WithMetrics(metrics).Run(context.Background()); err != nil {
				t.Fatal(err)
			}
			if aggregate, err := metrics.Aggregate(context.Background()); err != nil || aggregate.TotalEvaluations != 2 {
				t.Fatalf("acknowledged verdict metrics = %+v, err=%v", aggregate, err)
			}
			if len(f.source.records) != 2 {
				t.Fatalf("aggregate rows = %d want 2", len(f.source.records))
			}
			ids := map[string]bool{}
			for i, record := range f.source.records {
				if _, err := uuid.Parse(record.EvaluationID); err != nil || ids[record.EvaluationID] {
					t.Errorf("invalid or reused evaluation identity %q", record.EvaluationID)
				}
				ids[record.EvaluationID] = true
				if record.SchemaVersion != 1 || record.TaskID != f.lease.TaskID || record.Engine != f.lease.RequiredEngine || record.Model != f.lease.Contract.Model || record.Attempt != i+1 || record.FromState != "gate" || record.ToState != "accept" {
					t.Errorf("aggregate identity mismatch: %+v", record)
				}
				wantName := "first,unattempted"
				if record.GateName != wantName {
					t.Errorf("aggregate gate name mismatch: %q want %q", record.GateName, wantName)
				}
				wantOutcome := GateEvaluationOutcomeRejected
				if i == 1 {
					wantOutcome = GateEvaluationOutcomePassed
				}
				if record.Outcome != wantOutcome || record.Passed != (i == 1) || record.PolicyAction != "none" || record.Diagnostic != "" || record.ErrorClass != "" || record.UnavailableReason != "" || record.UnavailabilityClass != "" {
					t.Errorf("aggregate verdict mismatch: %+v", record)
				}
				if i == 0 && !reflect.DeepEqual(record.Violations, rejected.Violations) {
					t.Errorf("aggregate violations = %+v want %+v", record.Violations, rejected.Violations)
				}
			}
			f.trace.before(t, "audit:rejected", "audit:passed")
			f.trace.before(t, "audit:passed", "save")
		})
	}
}

func TestRunnerRuntimeVerdictAuditRecovery(t *testing.T) {
	for _, passed := range []bool{true, false} {
		for _, delivery := range []string{"missing", "refused", "uncertain", "wrapped_progress"} {
			for _, managed := range []bool{false, true} {
				for _, prior := range []bool{false, true} {
					t.Run(fmt.Sprintf("passed=%v/%s/managed=%v/prior=%v", passed, delivery, managed, prior), func(t *testing.T) {
						f := newRunnerContractFixture(t)
						if !prior {
							delete(f.store.checkpoints, f.lease.TaskID)
						}
						old := f.store.get(f.lease.TaskID)
						var saved *GateCheckpoint
						if old != nil {
							copy := *old
							saved = &copy
						}
						f.gates.fn = func(context.Context, int) (*gate.RunResult, error) { return &gate.RunResult{Accepted: passed}, nil }
						f.source.auditErr = errors.New("audit refused")
						f.source.auditCommits = delivery == "uncertain"
						if delivery == "wrapped_progress" {
							f.source.auditErr = &ProgressReportError{Err: f.source.auditErr}
						}
						var source TaskSource = f.source
						if delivery == "missing" {
							source = struct{ TaskSource }{f.source}
						}
						r := f.runtime(managed, source)
						metrics := NewInMemoryCollector()
						r.WithMetrics(metrics)
						frozen := PreparedOutcome{}
						r.SetTerminalAdmission(runnerContractAdmission{frozen: &frozen})
						err := r.Run(context.Background())
						var recovery *GateEvaluationRecoveryError
						if !errors.As(err, &recovery) {
							t.Fatalf("want GateEvaluationRecoveryError, got %v", err)
						}
						if aggregate, err := metrics.Aggregate(context.Background()); err != nil || aggregate.TotalEvaluations != 0 {
							t.Fatalf("metrics advanced after unacknowledged audit: %+v, err=%v", aggregate, err)
						}
						if delivery != "missing" && !errors.Is(err, f.source.auditErr) {
							t.Errorf("lost recorder cause: %v", err)
						}
						if len(f.trace.reports()) != 0 || !emptyAuditPreparedOutcome(frozen) || f.engine.calls != 1 || f.gates.calls != 1 || r.State() != StateGate || len(r.gateHistory) != 0 || r.revisionBudget.Used() != 0 {
							t.Errorf("continued after unacknowledged audit: trace=%v state=%v", f.trace.snapshot(), r.State())
						}
						if f.store.saveCount != 0 || f.store.deleteCount != 0 || !reflect.DeepEqual(f.store.get(f.lease.TaskID), saved) {
							t.Errorf("checkpoint changed: %+v want %+v", f.store.get(f.lease.TaskID), saved)
						}
						if slices.Contains(f.trace.snapshot(), "cleanup") || slices.Contains(f.trace.snapshot(), "disposition:completed") {
							t.Error("cleanup after unacknowledged audit")
						}
						f.evidence(t, true, prior)
						want := 0
						if delivery == "uncertain" {
							want = 1
						}
						if len(f.source.records) != want {
							t.Errorf("rows=%d want %d", len(f.source.records), want)
						}
					})
				}
			}
		}
	}
}

func TestRunnerRuntimeEmptyRosterSkipsVerdictAudit(t *testing.T) {
	for _, names := range [][]string{nil, {}} {
		for _, delivery := range []string{"acknowledged", "refused", "missing"} {
			t.Run(fmt.Sprintf("nil=%v/%s", names == nil, delivery), func(t *testing.T) {
				f := newRunnerContractFixture(t)
				f.lease.Contract.GateNames = names
				f.gates.fn = func(context.Context, int) (*gate.RunResult, error) {
					return &gate.RunResult{Accepted: true, Results: []gate.GateResult{}}, nil
				}
				var source TaskSource = f.source
				switch delivery {
				case "refused":
					f.source.auditErr = errors.New("unexpected audit write")
				case "missing":
					source = struct{ TaskSource }{f.source}
				}
				if err := f.runtime(false, source).Run(context.Background()); err != nil {
					t.Fatalf("empty roster did not complete normally: %v", err)
				}
				if len(f.source.records) != 0 {
					t.Fatalf("empty roster audit rows = %d want 0", len(f.source.records))
				}
				for _, operation := range f.trace.snapshot() {
					if operation == "audit:passed" || operation == "audit:rejected" {
						t.Fatalf("empty roster attempted audit: %v", f.trace.snapshot())
					}
				}
				if !slices.Equal(f.trace.reports(), []string{"complete"}) || f.engine.calls != 1 || f.gates.calls != 1 || f.store.saveCount != 1 || f.store.deleteCount != 1 || !slices.Contains(f.trace.snapshot(), "cleanup") {
					t.Fatalf("empty roster completion changed: %v", f.trace.snapshot())
				}
			})
		}
	}
	t.Run("non-empty/acknowledged", func(t *testing.T) {
		f := newRunnerContractFixture(t)
		f.lease.Contract.GateNames = []string{"verification"}
		f.gates.fn = func(context.Context, int) (*gate.RunResult, error) {
			return &gate.RunResult{Accepted: true}, nil
		}
		if err := f.runtime(false, nil).Run(context.Background()); err != nil {
			t.Fatal(err)
		}
		if len(f.source.records) != 1 || f.source.records[0].Outcome != GateEvaluationOutcomePassed || f.source.records[0].GateName != "verification" {
			t.Fatalf("non-empty roster aggregate rows = %+v want one passed verification row", f.source.records)
		}
		f.trace.before(t, "audit:passed", "save")
		f.trace.before(t, "audit:passed", "complete")
	})
	t.Run("non-empty/refused", func(t *testing.T) {
		f := newRunnerContractFixture(t)
		f.lease.Contract.GateNames = []string{"verification"}
		f.source.auditErr = errors.New("audit refused")
		err := f.runtime(false, nil).Run(context.Background())
		var recovery *GateEvaluationRecoveryError
		if !errors.As(err, &recovery) || !errors.Is(err, f.source.auditErr) {
			t.Fatalf("non-empty refused audit must hold in recovery: %v", err)
		}
		if len(f.trace.reports()) != 0 || len(f.source.records) != 0 || f.store.saveCount != 0 || f.store.deleteCount != 0 || slices.Contains(f.trace.snapshot(), "cleanup") {
			t.Fatalf("non-empty refused audit advanced: %v", f.trace.snapshot())
		}
		f.evidence(t, true, true)
	})
}

func emptyAuditPreparedOutcome(value PreparedOutcome) bool {
	return value.Binding.Equal(LeaseBinding{}) && value.Reports == nil && value.Entry == nil && value.Progress == nil && value.NotificationFailure == nil
}
