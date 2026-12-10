package event

import (
	"sync"
	"sync/atomic"

	"wefthq.dev/weft/internal/executor"
)

// Multiplexer merges event channels from multiple active executors into a
// single output channel. It implements a fan-in pattern: each call to Add
// spawns a goroutine that forwards events from the input channel to the
// shared output channel. When an input channel closes (executor exit), the
// goroutine exits and decrements the active count without blocking other
// sources.
type Multiplexer struct {
	output chan executor.Event
	active atomic.Int64

	closeOnce sync.Once
	stop      chan struct{}
	wg        sync.WaitGroup
}

// NewMultiplexer creates a new Multiplexer with the given output channel
// buffer size.
func NewMultiplexer(bufferSize int) *Multiplexer {
	return &Multiplexer{
		output: make(chan executor.Event, bufferSize),
		stop:   make(chan struct{}),
	}
}

// Add registers a new input channel and starts forwarding its events to the
// output channel. The taskID parameter is used for tracking purposes. When
// the input channel is closed, the forwarding goroutine exits and the active
// source count is decremented.
func (m *Multiplexer) Add(taskID string, ch <-chan executor.Event) {
	m.active.Add(1)
	m.wg.Add(1)
	go func() {
		// Decrement active before Done in one defer: Close waits on wg, so a
		// separate Done defer would let Close return with a non-zero count.
		defer func() {
			m.active.Add(-1)
			m.wg.Done()
		}()
		for {
			select {
			case <-m.stop:
				return
			case evt, ok := <-ch:
				if !ok {
					return
				}
				select {
				case m.output <- evt:
				case <-m.stop:
					return
				}
			}
		}
	}()
}

// Output returns the single merged output channel that receives events from
// all registered input channels.
func (m *Multiplexer) Output() <-chan executor.Event {
	return m.output
}

// ActiveCount returns the number of input channels currently being forwarded.
func (m *Multiplexer) ActiveCount() int {
	return int(m.active.Load())
}

// Close closes the output channel. It is safe to call multiple times.
// Call after input admission stops. Forwarders are cancelled and joined before
// output closes; engine source channels may remain open.
func (m *Multiplexer) Close() {
	m.closeOnce.Do(func() {
		close(m.stop)
		m.wg.Wait()
		close(m.output)
	})
}

// Done closes when forwarding is stopped, including a forced shutdown.
func (m *Multiplexer) Done() <-chan struct{} { return m.stop }
