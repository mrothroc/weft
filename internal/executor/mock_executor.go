package executor

import (
	"context"
	"time"
)

// MockEvent wraps an Event with an optional delay.
type MockEvent struct {
	Event Event
	Delay time.Duration
}

// WithDelay creates a MockEvent with a delay before sending.
func WithDelay(e Event, d time.Duration) MockEvent {
	return MockEvent{Event: e, Delay: d}
}

// MockExecutor implements Executor by emitting a preconfigured sequence of events.
type MockExecutor struct {
	events []MockEvent
}

// NewMockExecutor creates a MockExecutor that emits the given events.
// Plain Event values are wrapped with zero delay.
func NewMockExecutor(events ...Event) *MockExecutor {
	mocks := make([]MockEvent, len(events))
	for i, e := range events {
		mocks[i] = MockEvent{Event: e}
	}
	return &MockExecutor{events: mocks}
}

// NewMockExecutorWithDelays creates a MockExecutor with explicit delays.
func NewMockExecutorWithDelays(events ...MockEvent) *MockExecutor {
	return &MockExecutor{events: events}
}

// Execute sends all configured events on the returned channel.
// The workspace parameter is accepted for interface compatibility and
// ignored — MockExecutor produces canned events without subprocess work.
func (m *MockExecutor) Execute(ctx context.Context, _ string, quest *Quest) (<-chan Event, error) {
	ch := make(chan Event, len(m.events))
	go func() {
		defer close(ch)
		for _, me := range m.events {
			if me.Delay > 0 {
				select {
				case <-time.After(me.Delay):
				case <-ctx.Done():
					return
				}
			}
			select {
			case ch <- me.Event:
			case <-ctx.Done():
				return
			}
		}
	}()
	return ch, nil
}

// Compile-time check.
var _ Executor = (*MockExecutor)(nil)
