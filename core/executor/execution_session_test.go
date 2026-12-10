package executor

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestSessionObserverFailureCancelsAndJoinsProducer(t *testing.T) {
	done := make(chan struct{})
	failure := &RunStateRecoveryError{Err: errors.New("physical session observation refused")}
	engine := NewExecutorEngine(func(ctx context.Context, _ TaskLease, _ string) (<-chan AdapterEvent, error) {
		ch := make(chan AdapterEvent)
		go func() {
			defer close(ch)
			defer close(done)
			select {
			case ch <- AdapterEvent{Type: "native_session", Session: &AffinitySession{SessionID: "native"}}:
			case <-ctx.Done():
				return
			}
			select {
			case ch <- AdapterEvent{Type: "complete"}:
			case <-ctx.Done():
			}
		}()
		return ch, nil
	})
	observed := false
	ctx := WithSessionObserver(t.Context(), func(context.Context, AffinitySession) error { observed = true; return failure })
	_, err := engine.Execute(ctx, TaskLease{}, nil)
	if !observed || !errors.Is(err, failure) {
		t.Fatal("completion bypassed required observation", err)
	}
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("producer survived observer refusal")
	}
}
