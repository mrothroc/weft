package executor

import (
	"errors"
	"testing"
)

func TestExecutionObservationFinalVisitAndGrant(t *testing.T) {
	binding := LeaseBinding{Run: RunBinding{RunID: "run"}, ExecutionID: "execution", Lease: LeaseRef{Token: "lease", Generation: "opaque/2"}}
	ctx := WithLeaseBinding(t.Context(), binding)
	ctx = WithExecutionEvidenceCollector(ctx, binding, "fixture-pi", []int{ExecutionEvidenceVersion})
	collector := ExecutionEvidenceCollectorFromContext(ctx)
	collector.Require("first")
	collector.Require("second")
	first, finishFirst := collector.Begin(ctx, "first", "fixture-pi")
	PublishExecutionObservation(first, ExecutionObservation{SuccessfulCompletions: new(uint32(7))})
	finishFirst(nil)
	second, finishSecond := collector.Begin(ctx, "second", "fixture-pi")
	PublishExecutionObservation(second, ExecutionObservation{SuccessfulCompletions: new(uint32(2))})
	finishSecond(nil)
	before, err := collector.Build(binding)
	if err != nil {
		t.Fatal(err)
	}

	latest, finishLatest := collector.Begin(ctx, "first", "fixture-pi")
	PublishExecutionObservation(first, ExecutionObservation{SuccessfulCompletions: new(uint32(9))})
	count := uint32(1)
	PublishExecutionObservation(latest, ExecutionObservation{SuccessfulCompletions: &count})
	count = 9
	PublishExecutionObservation(latest, ExecutionObservation{SuccessfulCompletions: &count})
	finishLatest(nil)
	after, err := collector.Build(binding)
	if err != nil {
		t.Fatal(err)
	}
	old, inv := before.Invocations[0], after.Invocations[0]
	if inv.StageID != "first" || *inv.SuccessfulCompletions != 1 || inv.InvocationID == old.InvocationID ||
		after.Invocations[1].InvocationID != before.Invocations[1].InvocationID {
		t.Fatalf("wrong final visits: first=%+v second=%+v", after.Invocations[0], after.Invocations[1])
	}

	for _, field := range []string{"run", "execution", "generation"} {
		t.Run(field, func(t *testing.T) {
			stale := binding
			switch field {
			case "run":
				stale.Run.RunID = "different"
			case "execution":
				stale.ExecutionID = "different"
			case "generation":
				stale.Lease.Generation = "different"
			}
			if result, err := collector.Build(stale); result != nil || err == nil {
				t.Fatalf("old observations relabeled under %s: %+v", field, result)
			}
			successor := ExecutionEvidenceCollectorFromContext(WithExecutionEvidenceCollector(ctx, stale, "fixture-pi", []int{ExecutionEvidenceVersion}))
			successor.Require("first")
			if result, err := successor.Build(stale); result != nil || err == nil {
				t.Fatalf("new acquisition inherited observations: %+v", result)
			}
		})
	}
}

func TestExecutionObservationUnknownDoesNotBecomeZero(t *testing.T) {
	binding := LeaseBinding{Run: RunBinding{RunID: "run"}, ExecutionID: "execution", Lease: LeaseRef{Token: "lease", Generation: "opaque"}}
	ctx := WithExecutionEvidenceCollector(WithLeaseBinding(t.Context(), binding), binding, "fixture-pi", []int{ExecutionEvidenceVersion})
	collector := ExecutionEvidenceCollectorFromContext(ctx)
	for _, input := range []ExecutionObservation{
		{FailureCode: EvidenceUnavailable},
		{SuccessfulCompletions: new(uint32), FailureCode: EvidenceZeroCompletions},
	} {
		attempt, finish := collector.Begin(ctx, "execute", "fixture-pi")
		PublishExecutionObservation(attempt, input)
		finish(errors.New("launch failed"))
		got := collector.required["execute"].observation
		if (got.SuccessfulCompletions == nil) != (input.SuccessfulCompletions == nil) || got.FailureCode != input.FailureCode {
			t.Fatalf("observation presence changed: %+v", got)
		}
		if result, err := collector.Build(binding); result != nil || err == nil {
			t.Fatalf("failed observation became terminal evidence: %+v", result)
		}
	}
}
