package scheduler

import (
	"context"
	"errors"
	"testing"

	"wefthq.dev/weft/core/executor"
)

type stateUpdater struct {
	mockTaskUpdater
	token, from, state string
	err                error
}

func (s *stateUpdater) EnterWorkflowState(_ context.Context, token, from, state string) error {
	s.token, s.from, s.state = token, from, state
	return s.err
}
func TestLocalWorkflowStateForwarding(t *testing.T) {
	for _, outcome := range []string{"", "refused", "unavailable"} {
		t.Run(outcome, func(t *testing.T) {
			u := &stateUpdater{}
			if outcome != "" {
				u.err = &executor.ProgressReportError{Outcome: outcome, Err: errors.New("entry diagnostic")}
			}
			source := NewLocalTaskSource(nil, u, nil)
			err := source.EnterWorkflowState(context.Background(), "opaque", "before", "working")
			if u.token != "opaque" || u.state != "working" || u.from != "before" {
				t.Fatal("state was not forwarded")
			}
			if outcome == "" {
				if err != nil {
					t.Fatal(err)
				}
			} else {
				var report *executor.ProgressReportError
				if !errors.As(err, &report) || report.Outcome != outcome || !errors.Is(err, u.err) {
					t.Fatal(err)
				}
			}
		})
	}
	source := NewLocalTaskSource(nil, &mockTaskUpdater{}, nil)
	err := source.EnterWorkflowState(context.Background(), "opaque", "before", "working")
	var report *executor.ProgressReportError
	if !errors.As(err, &report) || report.Outcome != "unavailable" {
		t.Fatalf("missing updater accepted: %v", err)
	}
}

func TestLocalWorkflowStateMissingUpdater(t *testing.T) {
	for _, tc := range []struct {
		name   string
		source *LocalTaskSource
	}{
		{name: "nil_receiver"},
		{name: "nil_updater", source: NewLocalTaskSource(nil, nil, nil)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.source.EnterWorkflowState(context.Background(), "opaque", "before", "working")
			var report *executor.ProgressReportError
			if !errors.As(err, &report) || report.Outcome != executor.ProgressReportUnavailable {
				t.Fatalf("missing updater must be unavailable, got %v", err)
			}
		})
	}
}
