package dispatch

import (
	"context"
	"errors"
	"strings"
	"testing"

	"wefthq.dev/weft/core/plugin/daemonproto"
)

type startStateResolverFunc func(context.Context, WorkflowStartStateRequest) (WorkflowStartStateAnswer, error)

func (f startStateResolverFunc) ResolveWorkflowStartState(ctx context.Context, req WorkflowStartStateRequest) (WorkflowStartStateAnswer, error) {
	return f(ctx, req)
}

func TestWorkflowStartStateClassifier_NewKinds(t *testing.T) {
	for _, tc := range []struct{ code, kind, want string }{
		{"WORKFLOW_START_UNAVAILABLE", "workflow_start_unavailable", "provider_unavailable"},
		{"NOT_FOUND", "workflow_start_task_not_found", "task_not_found"},
	} {
		t.Run(tc.kind, func(t *testing.T) {
			outcome, known := ClassifyWorkflowStartStateError(daemonproto.ErrorWithKind(tc.code, "provider diagnostic", tc.kind))
			if !known || outcome.String() != tc.want {
				t.Fatalf("outcome=%s known=%v; want %s", outcome, known, tc.want)
			}
		})
	}
}

func TestApplyPluginStartState_UnavailableThenSuccess(t *testing.T) {
	calls := 0
	s := NewService(Deps{WorkflowStartStateResolver: startStateResolverFunc(func(context.Context, WorkflowStartStateRequest) (WorkflowStartStateAnswer, error) {
		calls++
		if calls == 1 {
			return WorkflowStartStateAnswer{}, daemonproto.ErrorWithKind("WORKFLOW_START_UNAVAILABLE", "temporary outage", "workflow_start_unavailable")
		}
		return WorkflowStartStateAnswer{StartState: "working", ProcessName: "fixture"}, nil
	})})
	spec := &WorkflowEnqueueSpec{StartState: "initial"}
	err := s.ApplyPluginStartState(t.Context(), spec, "fixture", "task", "opaque", nil)
	if err != nil || calls != 2 || spec.StartState != "working" {
		t.Fatalf("old fall-through control: error=%v calls=%d retries=%d state=%s; want recovery in two calls", err, calls, calls-1, spec.StartState)
	}
}

func TestApplyPluginStartState_TaskNotFound(t *testing.T) {
	calls := 0
	s := NewService(Deps{WorkflowStartStateResolver: startStateResolverFunc(func(context.Context, WorkflowStartStateRequest) (WorkflowStartStateAnswer, error) {
		calls++
		return WorkflowStartStateAnswer{}, daemonproto.ErrorWithKind("NOT_FOUND", "missing task detail", "workflow_start_task_not_found")
	})})
	spec := &WorkflowEnqueueSpec{StartState: "initial"}
	err := s.ApplyPluginStartState(t.Context(), spec, "fixture", "task", "opaque", nil)
	var missing *daemonproto.WorkflowStartTaskNotFoundError
	if !errors.As(err, &missing) || !strings.Contains(err.Error(), "workflow_start_state task not found") || calls != 1 || spec.StartState != "initial" {
		t.Fatalf("old fall-through control: error=%v calls=%d retries=%d state=%s; want named task-not-found failure", err, calls, calls-1, spec.StartState)
	}
}

func TestApplyPluginStartState_UnknownPreservesCause(t *testing.T) {
	cause := errors.New("unknown detail marker")
	calls := 0
	s := NewService(Deps{WorkflowStartStateResolver: startStateResolverFunc(func(context.Context, WorkflowStartStateRequest) (WorkflowStartStateAnswer, error) {
		calls++
		return WorkflowStartStateAnswer{}, cause
	})})
	spec := &WorkflowEnqueueSpec{StartState: "initial"}
	err := s.ApplyPluginStartState(t.Context(), spec, "fixture", "task", "opaque", nil)
	if !errors.Is(err, cause) || !strings.Contains(err.Error(), cause.Error()) || calls != 1 || spec.StartState != "initial" {
		t.Fatalf("unknown error lost detail/cause or changed state: %v calls=%d state=%s", err, calls, spec.StartState)
	}
}

func TestWorkflowStartStateClassifier_ExistingOutcomes(t *testing.T) {
	var nilUnavailable *daemonproto.WorkflowStartUnavailableError
	var nilMissing *daemonproto.WorkflowStartTaskNotFoundError
	for _, tc := range []struct {
		name  string
		err   error
		want  string
		known bool
	}{
		{"nil", nil, "mapped", false},
		{"nil_unavailable", nilUnavailable, "mapped", false},
		{"nil_missing", nilMissing, "mapped", false},
		{"declined", daemonproto.ErrorWithKind("WORKFLOW_START_DECLINED", "declined", "workflow_start_declined"), "declined", true},
		{"not_implemented", daemonproto.ErrorWithKind("WORKFLOW_START_NOT_IMPLEMENTED", "later", "workflow_start_not_implemented"), "not_implemented", true},
		{"method_kind", daemonproto.ErrorWithKind("NOT_FOUND", "absent", "method_not_found"), "method_absent", true},
		{"method_code", daemonproto.Error("METHOD_NOT_FOUND", "absent"), "method_absent", true},
		{"unknown_method", daemonproto.Error("UNKNOWN_METHOD", "absent"), "method_absent", true},
		{"bare_not_found", daemonproto.Error("NOT_FOUND", "missing"), "mapped", false},
		{"conflicting_pair", daemonproto.ErrorWithKind("METHOD_NOT_FOUND", "conflicting", "workflow_start_unavailable"), "mapped", false},
		{"unavailable_code_decline_kind", daemonproto.ErrorWithKind("WORKFLOW_START_UNAVAILABLE", "conflicting", "workflow_start_declined"), "mapped", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			outcome, known := ClassifyWorkflowStartStateError(tc.err)
			if outcome.String() != tc.want || known != tc.known {
				t.Fatalf("outcome=%s known=%v want %s %v", outcome, known, tc.want, tc.known)
			}
		})
	}
}
