package execproc

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestWithoutValuesPreservesCancellationAndDeadline(t *testing.T) {
	type key struct{}
	parent, cancel := context.WithTimeout(context.WithValue(t.Context(), key{}, "secret"), time.Second)
	defer cancel()
	ctx := WithoutValues(parent)
	if ctx.Value(key{}) != nil {
		t.Fatal("context value leaked")
	}
	want, _ := parent.Deadline()
	got, ok := ctx.Deadline()
	if !ok || !got.Equal(want) || ctx.Done() != parent.Done() || ctx.Err() != nil {
		t.Fatal("deadline/cancellation not inherited")
	}
	cancel()
	if !errors.Is(ctx.Err(), context.Canceled) {
		t.Fatal(ctx.Err())
	}
}

func TestDeadlineContextKeepsAbsoluteRealDeadline(t *testing.T) {
	deadline := time.Now().Add(time.Hour)
	ctx, cancel := DeadlineContext(t.Context(), deadline, nil)
	defer cancel()
	if got, ok := ctx.Deadline(); !ok || !got.Equal(deadline) {
		t.Fatalf("deadline = %v, %v; want exactly %v", got, ok, deadline)
	}
	expired := time.Now().Add(-time.Second)
	past, cancelPast := DeadlineContext(t.Context(), expired, func(time.Duration) <-chan struct{} {
		t.Fatal("an elapsed deadline armed the injected source")
		return nil
	})
	defer cancelPast()
	if got, ok := past.Deadline(); !ok || !got.Equal(expired) || !errors.Is(past.Err(), context.DeadlineExceeded) {
		t.Fatalf("elapsed deadline = %v, %v, %v", got, ok, past.Err())
	}
}

func TestDeadlineContextUsesInjectedSource(t *testing.T) {
	for _, carried := range []bool{false, true} {
		fired := make(chan struct{})
		var armed time.Duration
		source := TimeoutSource(func(d time.Duration) <-chan struct{} {
			armed = d
			return fired
		})
		parent, explicit := t.Context(), source
		if carried {
			parent, explicit = WithTimeoutSource(parent, source), nil
		}
		ctx, cancel := DeadlineContext(parent, time.Now().Add(time.Hour), explicit)
		if armed <= 0 || armed > time.Hour {
			t.Fatalf("carried=%v: source armed for %s", carried, armed)
		}
		if ctx.Err() != nil {
			t.Fatalf("carried=%v: expired before the source fired: %v", carried, ctx.Err())
		}
		close(fired)
		<-ctx.Done()
		if !errors.Is(ctx.Err(), context.DeadlineExceeded) {
			t.Fatalf("carried=%v: err = %v", carried, ctx.Err())
		}
		cancel()
	}
}
