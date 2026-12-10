package executor

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"wefthq.dev/weft/core/gate"
)

type engineEscalationSource struct {
	stubTaskSource
	reports int
}

func (s *engineEscalationSource) Escalate(ctx context.Context, token string, event EscalationEvent) error {
	s.reports++
	return s.stubTaskSource.Escalate(ctx, token, event)
}
func TestRuntimeEngineEscalationUsesOneFinalizer(t *testing.T) {
	for _, refused := range []bool{false, true} {
		t.Run(map[bool]string{false: "confirmed", true: "refused"}[refused], func(t *testing.T) {
			source := &engineEscalationSource{}
			if refused {
				source.escalateErr = errors.New("fixture terminal refusal")
			}
			engine := &stubEngine{executeErr: &EscalationError{Question: "fixture decision"}}
			err := newRuntime(&stubProvisioner{}, engine, &stubGateRunner{}, source).Run(t.Context())
			if source.reports != 1 || source.failed || source.completed || engine.callCount != 1 {
				t.Fatalf("reports=%d fail=%v complete=%v attempts=%d err=%v", source.reports, source.failed, source.completed, engine.callCount, err)
			}
			if source.lastEscalation == nil || source.lastEscalation.Question != "fixture decision" {
				t.Fatalf("question lost: %+v", source.lastEscalation)
			}
			var terminal *TerminalReportError
			var handled *HandledRunError
			if refused && !errors.As(err, &terminal) || !refused && !errors.As(err, &handled) {
				t.Fatalf("terminal classification=%v", err)
			}
		})
	}
}

func TestRuntimeTypedNilEscalationFailsWithoutPanic(t *testing.T) {
	defer func() {
		if p := recover(); p != nil {
			t.Errorf("typed-nil escalation panicked: %v", p)
		}
	}()
	var empty *EscalationError
	source := &engineEscalationSource{}
	err := newRuntime(&stubProvisioner{}, &stubEngine{executeErr: empty}, &stubGateRunner{}, source).Run(t.Context())
	var handled *HandledRunError
	if !errors.As(err, &handled) || !source.failed || source.reports != 0 || source.completed {
		t.Fatalf("nil escalation misclassified: err=%v source=%+v", err, source)
	}
}

func TestRuntimeEngineEscalationPreservesOptionsInitial(t *testing.T) {
	options := []string{"Continue", "continue", "Continue", "Stop: preserve files"}
	source := &engineEscalationSource{}
	engine := &stubEngine{executeErr: &EscalationError{Question: "Choose the next step", Options: options}}
	err := newRuntime(&stubProvisioner{}, engine, &stubGateRunner{}, source).Run(t.Context())
	var handled *HandledRunError
	if !errors.As(err, &handled) || source.reports != 1 || source.failed || source.completed || engine.callCount != 1 {
		t.Fatalf("expected one initial engine escalation: reports=%d attempts=%d err=%v", source.reports, engine.callCount, err)
	}
	if source.lastEscalation == nil || source.lastEscalation.Question != "Choose the next step" {
		t.Fatalf("initial escalation question lost: %+v", source.lastEscalation)
	}
	if !slices.Equal(source.lastEscalation.Options, options) {
		t.Fatalf("initial escalation options lost or changed: got %q, want %q", source.lastEscalation.Options, options)
	}
}

type optionsAfterRetryEngine struct {
	options []string
	calls   int
}

func (e *optionsAfterRetryEngine) Execute(context.Context, TaskLease, *Workspace) (gate.StageOutput, error) {
	e.calls++
	switch e.calls {
	case 1:
		return gate.StageOutput{}, errors.New("HTTP 429 overloaded")
	case 2:
		return gate.StageOutput{}, fmt.Errorf("engine decision: %w", &EscalationError{Question: "Choose recovery after HTTP 529", Options: e.options})
	default:
		return gate.StageOutput{}, errors.New("unexpected engine invocation after escalation")
	}
}

func TestRuntimeEngineEscalationPreservesOptionsAfterTransientRetry(t *testing.T) {
	options := []string{"Continue", "continue", "Continue", "Stop: preserve files"}
	source := &engineEscalationSource{}
	engine := &optionsAfterRetryEngine{options: options}
	runner := newRuntime(&stubProvisioner{}, engine, &stubGateRunner{}, source)
	runner.transientRetryMax = 2
	runner.retryWaitFunc = func(context.Context, time.Duration) error { return nil }
	err := runner.Run(t.Context())
	if engine.calls != 2 {
		t.Fatalf("engine escalation was retried: got %d invocations, want 2", engine.calls)
	}
	var handled *HandledRunError
	if !errors.As(err, &handled) || source.reports != 1 || source.failed || source.completed {
		t.Fatalf("expected one post-retry escalation: reports=%d err=%v", source.reports, err)
	}
	if source.lastEscalation == nil || source.lastEscalation.Question != "Choose recovery after HTTP 529" {
		t.Fatalf("post-retry escalation question lost: %+v", source.lastEscalation)
	}
	if !slices.Equal(source.lastEscalation.Options, options) {
		t.Fatalf("post-retry escalation options lost or changed: got %q, want %q", source.lastEscalation.Options, options)
	}
}
