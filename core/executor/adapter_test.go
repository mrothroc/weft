package executor

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/core/gate"
)

func TestExecutorEngine_Complete(t *testing.T) {
	engine := NewExecutorEngine(func(_ context.Context, _ TaskLease, _ string) (<-chan AdapterEvent, error) {
		ch := make(chan AdapterEvent, 1)
		ch <- AdapterEvent{
			Type: "complete",
			Evidence: []AdapterEvidence{
				{Type: "command", Content: "all tests passed", Source: "go test"},
			},
		}
		close(ch)
		return ch, nil
	})

	output, err := engine.Execute(context.Background(), TaskLease{TaskID: "t1"}, &Workspace{})
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if output.Stage != "execute" {
		t.Errorf("Stage = %q, want %q", output.Stage, "execute")
	}
	if output.Data != "all tests passed" {
		t.Errorf("Data = %v, want %q", output.Data, "all tests passed")
	}
}

func TestExecutorEngine_MultipleEvidence(t *testing.T) {
	engine := NewExecutorEngine(func(_ context.Context, _ TaskLease, _ string) (<-chan AdapterEvent, error) {
		ch := make(chan AdapterEvent, 2)
		ch <- AdapterEvent{Type: "progress", Percentage: 50, Message: "halfway"}
		ch <- AdapterEvent{
			Type: "complete",
			Evidence: []AdapterEvidence{
				{Type: "command", Content: "stdout output", Source: "exec"},
				{Type: "file", Content: "file changes", Source: "git diff"},
			},
		}
		close(ch)
		return ch, nil
	})

	output, err := engine.Execute(context.Background(), TaskLease{}, &Workspace{})
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	data, ok := output.Data.(string)
	if !ok {
		t.Fatalf("Data type = %T, want string", output.Data)
	}
	if data != "stdout output\n---\nfile changes" {
		t.Errorf("Data = %q, want combined evidence", data)
	}
}

func TestExecutorEngine_Failed(t *testing.T) {
	engine := NewExecutorEngine(func(_ context.Context, _ TaskLease, _ string) (<-chan AdapterEvent, error) {
		ch := make(chan AdapterEvent, 1)
		ch <- AdapterEvent{
			Type:   "failed",
			Reason: "compilation error",
		}
		close(ch)
		return ch, nil
	})

	output, err := engine.Execute(context.Background(), TaskLease{}, &Workspace{})
	if err == nil {
		t.Fatal("expected error on failed event")
	}

	var execErr *ExecutionError
	if !errors.As(err, &execErr) {
		t.Fatalf("error type = %T, want *ExecutionError", err)
	}
	if execErr.Reason != "compilation error" {
		t.Errorf("Reason = %q, want %q", execErr.Reason, "compilation error")
	}
	if output.Stage != "" || output.Data != nil {
		t.Fatalf("failed/EOF engine invented output: %+v", output)
	}

}

func TestExecutorEngine_Escalate(t *testing.T) {
	engine := NewExecutorEngine(func(_ context.Context, _ TaskLease, _ string) (<-chan AdapterEvent, error) {
		ch := make(chan AdapterEvent, 1)
		ch <- AdapterEvent{
			Type:     "escalate",
			Question: "which database should I use?",
		}
		close(ch)
		return ch, nil
	})

	_, err := engine.Execute(context.Background(), TaskLease{}, &Workspace{})
	if err == nil {
		t.Fatal("expected error on escalation event")
	}

	var escErr *EscalationError
	if !errors.As(err, &escErr) {
		t.Fatalf("error type = %T, want *EscalationError", err)
	}
	if escErr.Question != "which database should I use?" {
		t.Errorf("Question = %q, want %q", escErr.Question, "which database should I use?")
	}
}

func TestExecutorEnginePreservesEscalationOptions(t *testing.T) {
	options := []string{"Continue", "continue", "Continue", "Stop: preserve files"}
	want := slices.Clone(options)
	engine := NewExecutorEngine(func(context.Context, TaskLease, string) (<-chan AdapterEvent, error) {
		events := make(chan AdapterEvent, 1)
		events <- AdapterEvent{Type: "escalate", Question: "Choose the next step", Options: options}
		close(events)
		return events, nil
	})
	_, err := engine.Execute(t.Context(), TaskLease{}, &Workspace{})
	var escalation *EscalationError
	if !errors.As(err, &escalation) || escalation == nil || escalation.Question != "Choose the next step" {
		t.Fatalf("expected engine escalation, got %v", err)
	}
	if !slices.Equal(escalation.Options, want) {
		t.Fatalf("adapter escalation options lost or changed: got %q, want %q", escalation.Options, want)
	}
	options[0] = "source changed after Execute"
	if !slices.Equal(escalation.Options, want) {
		t.Fatalf("adapter escalation options alias the source: got %q, want %q", escalation.Options, want)
	}
}

func TestExecutorEngine_StartError(t *testing.T) {
	engine := NewExecutorEngine(func(_ context.Context, _ TaskLease, _ string) (<-chan AdapterEvent, error) {
		return nil, errors.New("binary not found")
	})

	_, err := engine.Execute(context.Background(), TaskLease{}, &Workspace{})
	if err == nil {
		t.Fatal("expected error on start failure")
	}
	if !errors.Is(err, err) { // just verify it's non-nil
		t.Errorf("unexpected error: %v", err)
	}
}

func TestExecutorEngine_NoCompletionEvent(t *testing.T) {
	engine := NewExecutorEngine(func(_ context.Context, _ TaskLease, _ string) (<-chan AdapterEvent, error) {
		ch := make(chan AdapterEvent, 1)
		ch <- AdapterEvent{Type: "progress", Percentage: 100}
		close(ch)
		return ch, nil
	})

	output, err := engine.Execute(context.Background(), TaskLease{}, &Workspace{})
	if err == nil || !strings.Contains(err.Error(), "no completion event received") {
		t.Fatal("expected error when no completion event")
	}
	if output.Stage != "" || output.Data != nil {
		t.Fatalf("failed/EOF engine invented output: %+v", output)
	}

}

func TestExecutorEngine_CompleteEndsRunWithoutWaitingForClose(t *testing.T) {
	engine := NewExecutorEngine(func(ctx context.Context, _ TaskLease, _ string) (<-chan AdapterEvent, error) {
		ch := make(chan AdapterEvent)
		go func() {
			ch <- AdapterEvent{
				Type:     "complete",
				Evidence: []AdapterEvidence{{Type: "output", Content: "completed output"}},
			}
			<-ctx.Done()
			close(ch)
		}()
		return ch, nil
	})

	type result struct {
		output gate.StageOutput
		err    error
	}
	done := make(chan result, 1)
	go func() {
		output, err := engine.Execute(context.Background(), TaskLease{}, &Workspace{})
		done <- result{output: output, err: err}
	}()

	select {
	case r := <-done:
		if r.err != nil {
			t.Fatalf("Execute: %v", r.err)
		}
		if r.output.Data != "completed output" {
			t.Errorf("Data = %v, want %q", r.output.Data, "completed output")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Execute did not return after complete event; it waited for the channel to close")
	}
}

func TestExecutorEngine_CompleteCancelsAndDrainsProducer(t *testing.T) {
	done := make(chan struct{})
	engine := NewExecutorEngine(func(ctx context.Context, _ TaskLease, _ string) (<-chan AdapterEvent, error) {
		ch := make(chan AdapterEvent)
		go func() {
			ch <- AdapterEvent{
				Type:     "complete",
				Evidence: []AdapterEvidence{{Type: "output", Content: "completed output"}},
			}
			<-ctx.Done()
			close(ch)
			close(done)
		}()
		return ch, nil
	})

	type result struct {
		output gate.StageOutput
		err    error
	}
	executed := make(chan result, 1)
	go func() {
		output, err := engine.Execute(context.Background(), TaskLease{}, &Workspace{})
		executed <- result{output: output, err: err}
	}()

	select {
	case r := <-executed:
		if r.err != nil {
			t.Fatalf("Execute: %v", r.err)
		}
		if r.output.Data != "completed output" {
			t.Errorf("Data = %v, want %q", r.output.Data, "completed output")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Execute did not return after complete event")
	}

	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("producer did not observe cancellation and exit after Execute returned")
	}
}

func TestExecutorEngine_EventsAfterCompleteIgnored(t *testing.T) {
	engine := NewExecutorEngine(func(ctx context.Context, _ TaskLease, _ string) (<-chan AdapterEvent, error) {
		ch := make(chan AdapterEvent)
		go func() {
			defer close(ch)
			ch <- AdapterEvent{
				Type:     "complete",
				Evidence: []AdapterEvidence{{Type: "output", Content: "output A"}},
			}
			select {
			case ch <- AdapterEvent{Type: "failed", Reason: "must be ignored"}:
			case <-ctx.Done():
			}
			select {
			case ch <- AdapterEvent{
				Type:     "complete",
				Evidence: []AdapterEvidence{{Type: "output", Content: "output B"}},
			}:
			case <-ctx.Done():
			}
		}()
		return ch, nil
	})

	output, err := engine.Execute(context.Background(), TaskLease{}, &Workspace{})
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if output.Data != "output A" {
		t.Errorf("Data = %v, want %q", output.Data, "output A")
	}
	if tail := engine.OutputTail(); tail != "output A" {
		t.Errorf("OutputTail = %q, want %q", tail, "output A")
	}
}

func TestExecutorEngine_PrefersOutputEvidence(t *testing.T) {
	engine := NewExecutorEngine(func(_ context.Context, _ TaskLease, _ string) (<-chan AdapterEvent, error) {
		ch := make(chan AdapterEvent, 1)
		ch <- AdapterEvent{
			Type: "complete",
			Evidence: []AdapterEvidence{
				{Type: "output", Content: "the final answer", Source: "exec"},
				{Type: "logs", Content: "tool execution debug logs\nmore logs", Source: "exec"},
			},
		}
		close(ch)
		return ch, nil
	})

	output, err := engine.Execute(context.Background(), TaskLease{}, &Workspace{})
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	data, ok := output.Data.(string)
	if !ok {
		t.Fatalf("Data type = %T, want string", output.Data)
	}
	if data != "the final answer" {
		t.Errorf("Data = %q, want stdout-only content", data)
	}
	if strings.Contains(data, "debug logs") {
		t.Errorf("Data should not contain stderr logs: %q", data)
	}
}

func TestExecutorEngine_OutputOnlyNoLogs(t *testing.T) {
	engine := NewExecutorEngine(func(_ context.Context, _ TaskLease, _ string) (<-chan AdapterEvent, error) {
		ch := make(chan AdapterEvent, 1)
		ch <- AdapterEvent{
			Type: "complete",
			Evidence: []AdapterEvidence{
				{Type: "output", Content: "clean stdout output", Source: "exec"},
			},
		}
		close(ch)
		return ch, nil
	})

	output, err := engine.Execute(context.Background(), TaskLease{}, &Workspace{})
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if output.Data != "clean stdout output" {
		t.Errorf("Data = %v, want %q", output.Data, "clean stdout output")
	}
}

func TestExecutorEngine_FallbackWhenNoOutputType(t *testing.T) {
	// When no "output" type evidence exists, fall back to concatenating all.
	engine := NewExecutorEngine(func(_ context.Context, _ TaskLease, _ string) (<-chan AdapterEvent, error) {
		ch := make(chan AdapterEvent, 1)
		ch <- AdapterEvent{
			Type: "complete",
			Evidence: []AdapterEvidence{
				{Type: "command", Content: "legacy output", Source: "exec"},
				{Type: "file", Content: "file changes", Source: "git diff"},
			},
		}
		close(ch)
		return ch, nil
	})

	output, err := engine.Execute(context.Background(), TaskLease{}, &Workspace{})
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	data, ok := output.Data.(string)
	if !ok {
		t.Fatalf("Data type = %T, want string", output.Data)
	}
	if data != "legacy output\n---\nfile changes" {
		t.Errorf("Data = %q, want concatenated fallback", data)
	}
}

func TestExecutorEngineTypedFailureRetainsOutput(t *testing.T) {
	failure := &SessionContinuityError{Reason: "SESSION_RESUME_UNAVAILABLE"}
	engine := NewExecutorEngine(func(context.Context, TaskLease, string) (<-chan AdapterEvent, error) {
		ch := make(chan AdapterEvent, 1)
		ch <- AdapterEvent{Type: "failed", Err: failure, Output: "retained failure output"}
		close(ch)
		return ch, nil
	})
	_, err := engine.Execute(t.Context(), TaskLease{}, &Workspace{})
	if !errors.Is(err, failure) || engine.OutputTail() != "retained failure output" {
		t.Fatalf("failure=%v tail=%q", err, engine.OutputTail())
	}
}
