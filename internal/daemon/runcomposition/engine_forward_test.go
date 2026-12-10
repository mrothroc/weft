package runcomposition

import (
	"context"
	"errors"
	"fmt"
	"runtime"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"wefthq.dev/weft/core/executor"
	iexecutor "wefthq.dev/weft/internal/executor"
)

func forwarderGoroutineCount() int {
	// Count only the production forwarder, not unrelated package goroutines.
	buffer := make([]byte, 1<<20)
	n := runtime.Stack(buffer, true)
	return strings.Count(string(buffer[:n]), "runcomposition.forwardEngineEvents(")
}

func TestEngineForwarderStopsWhenConsumerCancels(t *testing.T) {
	for _, event := range []iexecutor.Event{iexecutor.ProgressEvent{}, iexecutor.CompleteEvent{}, iexecutor.FailedEvent{}} {
		t.Run(event.Type(), func(t *testing.T) {
			before := forwarderGoroutineCount()
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			events := make(chan iexecutor.Event)
			output := make(chan executor.AdapterEvent)
			done := make(chan struct{})
			go func() { defer close(done); forwardEngineEvents(ctx, events, output) }()
			// The unbuffered source rendezvous proves the forwarder accepted an event.
			events <- event
			cancel()
			select {
			case <-done:
			case <-time.After(time.Second):
				// Unblock the original implementation too, so the RED arm leaks nothing.
				close(events)
				for range output {
				}
				<-done
				t.Fatal("forwarder survived cancellation with an undrained consumer")
			}
			if after := forwarderGoroutineCount(); after != before {
				t.Fatalf("forwarder goroutine count: before=%d after=%d", before, after)
			}
		})
	}
	t.Run("idle-source", func(t *testing.T) {
		before := forwarderGoroutineCount()
		ctx, cancel := context.WithCancel(context.Background())
		events := make(chan iexecutor.Event)
		output := make(chan executor.AdapterEvent)
		done := make(chan struct{})
		go func() { defer close(done); forwardEngineEvents(ctx, events, output) }()
		cancel()
		select {
		case <-done:
		case <-time.After(time.Second):
			close(events)
			<-done
			t.Fatal("forwarder survived cancellation with an idle source")
		}
		if after := forwarderGoroutineCount(); after != before {
			t.Fatalf("forwarder goroutine count: before=%d after=%d", before, after)
		}
	})
}

func TestEngineForwarderPreservesEventsAndCloses(t *testing.T) {
	source := make(chan iexecutor.Event, 3)
	source <- iexecutor.ProgressEvent{Message: "progress fixture"}
	source <- iexecutor.CompleteEvent{}
	source <- iexecutor.FailedEvent{Reason: "failure fixture"}
	close(source)
	output := make(chan executor.AdapterEvent, 3)
	forwardEngineEvents(context.Background(), source, output)
	var types []string
	for event := range output {
		types = append(types, event.Type)
	}
	if strings.Join(types, ",") != "progress,complete,failed" {
		t.Fatalf("event sequence=%v", types)
	}
}

func TestEngineForwarderEscalationReturnsTypedError(t *testing.T) {
	engine := executor.NewExecutorEngine(func(ctx context.Context, _ executor.TaskLease, _ string) (<-chan executor.AdapterEvent, error) {
		source := make(chan iexecutor.Event, 1)
		source <- iexecutor.EscalateEvent{Question: "fixture decision"}
		close(source)
		output := make(chan executor.AdapterEvent, 16)
		go forwardEngineEvents(ctx, source, output)
		return output, nil
	})
	_, err := engine.Execute(t.Context(), executor.TaskLease{}, &executor.Workspace{})
	var escalation *executor.EscalationError
	if !errors.As(err, &escalation) || escalation.Question != "fixture decision" {
		t.Fatalf("escalation lost: %v", err)
	}
}

func TestEngineForwarderPreservesEscalationOptions(t *testing.T) {
	options := []string{"Continue", "continue", "Continue", "Stop: preserve files"}
	want := slices.Clone(options)
	source := make(chan iexecutor.Event, 1)
	source <- iexecutor.EscalateEvent{Question: "Choose the next step", Options: options}
	close(source)
	output := make(chan executor.AdapterEvent, 1)
	forwardEngineEvents(t.Context(), source, output)
	event, ok := <-output
	if !ok || event.Type != "escalate" || event.Question != "Choose the next step" {
		t.Fatalf("expected converted escalation, got %+v (open=%v)", event, ok)
	}
	if !slices.Equal(event.Options, want) {
		t.Fatalf("forwarded escalation options lost or changed: got %q, want %q", event.Options, want)
	}
	options[0] = "source changed after conversion"
	if !slices.Equal(event.Options, want) {
		t.Fatalf("forwarded escalation options alias the source: got %q, want %q", event.Options, want)
	}
	if _, ok := <-output; ok {
		t.Fatal("forwarder emitted more than one escalation")
	}
}

type nativeBufferedExecutor struct {
	events func(context.Context) <-chan iexecutor.Event
}

func (e nativeBufferedExecutor) Execute(ctx context.Context, _ string, _ *iexecutor.Quest) (<-chan iexecutor.Event, error) {
	return e.events(ctx), nil
}
func nativeForwardEngine(t *testing.T, source func(context.Context) <-chan iexecutor.Event) executor.RuntimeEngine {
	t.Helper()
	registry := iexecutor.NewExecutorRegistry()
	registry.RegisterAdapter("fixture", func(iexecutor.ExecutorConfig) (iexecutor.Executor, error) { return nativeBufferedExecutor{source}, nil })
	if err := registry.LoadFromConfig([]iexecutor.ExecutorConfig{{Name: "native", Adapter: "fixture"}}); err != nil {
		t.Fatal(err)
	}
	engine, err := EngineFactoryFromRegistry(registry)("native")
	if err != nil {
		t.Fatal(err)
	}
	return engine
}
func nativeForwardLease() executor.TaskLease {
	return executor.TaskLease{RequiredEngine: "native", StageExecution: &executor.StageExecution{Engine: "native", Adapter: "fixture"}, TaskSpec: []byte(`{"task":{"id":"fixture","description":"opaque"}}`)}
}
func TestNativeForwarderDiscardsCanceledBufferedSuffix(t *testing.T) {
	for attempt := 0; attempt < 256; attempt++ {
		engine := nativeForwardEngine(t, func(context.Context) <-chan iexecutor.Event {
			events := make(chan iexecutor.Event, 64)
			for i := 0; i < 64; i++ {
				events <- iexecutor.ProgressEvent{Output: "must be discarded"}
			}
			close(events)
			return events
		})
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		_, err := engine.Execute(ctx, nativeForwardLease(), &executor.Workspace{})
		if err == nil || engine.(executor.OutputTailer).OutputTail() != "" {
			t.Fatalf("canceled buffered event published on attempt %d: err=%v tail=%q", attempt, err, engine.(executor.OutputTailer).OutputTail())
		}
	}
}
func TestNativeForwarderCancellationJoinsProducer(t *testing.T) {
	ready, release := make(chan struct{}), make(chan struct{})
	var joined atomic.Bool
	engine := nativeForwardEngine(t, func(ctx context.Context) <-chan iexecutor.Event {
		events := make(chan iexecutor.Event)
		go func() {
			events <- iexecutor.ProgressEvent{Output: "published prefix"}
			close(ready)
			<-ctx.Done()
			<-release
			joined.Store(true)
			close(events)
		}()
		return events
	})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() { _, err := engine.Execute(ctx, nativeForwardLease(), &executor.Workspace{}); done <- err }()
	<-ready
	cancel()
	select {
	case err := <-done:
		close(release)
		t.Fatalf("returned before producer joined: %v", err)
	case <-time.After(40 * time.Millisecond):
	}
	close(release)
	select {
	case <-done:
		if !joined.Load() {
			t.Fatal("producer not joined")
		}
	case <-time.After(time.Second):
		t.Fatal("canceled producer did not drain")
	}
}

func TestNativeFailureTranslationPreservesTypedCause(t *testing.T) {
	resume := &iexecutor.SessionResumeError{Adapter: "codex", Reason: "missing retained context", Started: true}
	for _, source := range []error{resume, fmt.Errorf("adapter: %w", resume)} {
		translated := nativeExecutionError(source)
		var continuity *executor.SessionContinuityError
		if !errors.As(translated, &continuity) || continuity.Reason != "SESSION_RESUME_UNAVAILABLE" || !errors.Is(translated, resume) || !strings.Contains(translated.Error(), "missing retained context") || !strings.Contains(translated.Error(), "started=true") {
			t.Fatal(translated)
		}
		upstream := make(chan iexecutor.Event, 1)
		upstream <- iexecutor.FailedEvent{Err: source, Reason: source.Error()}
		close(upstream)
		output := make(chan executor.AdapterEvent, 1)
		forwardEngineEvents(t.Context(), upstream, output)
		event := <-output
		if !errors.Is(event.Err, resume) {
			t.Fatal("stream lost typed resume error", event)
		}
	}
	native := &executor.ExecutionFailureError{Reason: "NATIVE_MODEL_MISMATCH", Message: "wrong model", InspectionRequired: true}
	if nativeExecutionError(native) != native {
		t.Fatal("non-resume error was replaced")
	}
}
