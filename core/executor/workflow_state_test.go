package executor

import (
	"context"
	"errors"
	"strings"
	"testing"
)

type stateTestSource struct {
	MockTaskSource
	calls        int
	from, state  string
	err          error
	auditRecords []GateEvaluationRecord
}

func (s *stateTestSource) EnterWorkflowState(_ context.Context, _ string, from, state string) error {
	s.from, s.state = from, state
	s.calls++
	return s.err
}
func TestReportWorkflowState(t *testing.T) {
	for _, tc := range []struct {
		name, outcome string
		err           error
	}{
		{"accepted", "", nil}, {"refused", "refused", reportMarker{"refused", errors.New("denied")}}, {"unavailable", "unavailable", errors.New("offline")}, {"cancel", "", context.Canceled},
	} {
		t.Run(tc.name, func(t *testing.T) {
			source := &stateTestSource{err: tc.err}
			err := ReportWorkflowState(context.Background(), source, "token", "before", "working")
			if source.from != "before" || source.state != "working" {
				t.Fatal("execution edge was not forwarded")
			}
			if tc.err == nil {
				if err != nil {
					t.Fatal(err)
				}
				return
			}
			if !errors.Is(err, tc.err) || !strings.Contains(err.Error(), `workflow_state "working"`) {
				t.Fatalf("context/cause lost: %v", err)
			}
			var report *ProgressReportError
			if tc.outcome != "" && (!errors.As(err, &report) || report.Outcome != tc.outcome) {
				t.Fatal(err)
			}
		})
	}
	err := ReportWorkflowState(context.Background(), &MockTaskSource{}, "token", "", "working")
	var report *ProgressReportError
	if !errors.As(err, &report) || report.Outcome != "unavailable" {
		t.Fatalf("missing capability accepted: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	source := &stateTestSource{}
	if err := ReportWorkflowState(ctx, source, "token", "", "working"); !errors.Is(err, context.Canceled) || source.calls != 0 {
		t.Fatalf("called after cancellation: %v", err)
	}
}

func TestFlatRuntimeDoesNotReportWorkflowState(t *testing.T) {
	source := &stateTestSource{}
	runtime := newRuntime(&stubProvisioner{}, &stubEngine{}, &stubGateRunner{}, source)
	if err := runtime.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if source.calls != 0 {
		t.Fatalf("flat runtime invented %d workflow entries", source.calls)
	}
}

func TestReportWorkflowStateCapturedLossDoesNotWrite(t *testing.T) {
	source := &stateTestSource{}
	lost := &LeaseLostError{Loss: LeaseLoss{Reason: LeaseLossExpired}}
	err := ReportWorkflowState(WithLeaseLossGuard(context.Background(), capturedLossGuard{lost}), source, "token", "before", "after")
	if !errors.Is(err, ErrLeaseLost) || source.calls != 0 {
		t.Fatalf("captured loss admitted workflow state write: err=%v calls=%d", err, source.calls)
	}
}

func (s *stateTestSource) RecordGateEvaluation(_ context.Context, record GateEvaluationRecord) error {
	s.auditRecords = append(s.auditRecords, record)
	return nil
}
