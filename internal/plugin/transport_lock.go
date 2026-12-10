package plugin

import (
	"context"
	"sync"
)

// transportMutex permits cancellation before ownership, without a lock waiter
// that could acquire after its caller returns. Its zero value is ready for use.
type transportMutex struct {
	once      sync.Once
	gate      chan struct{}
	handoffMu sync.Mutex
	pending   map[any]func()
}

func (m *transportMutex) init() { m.once.Do(func() { m.gate = make(chan struct{}, 1) }) }

func (m *transportMutex) Lock() {
	m.init()
	m.gate <- struct{}{}
}

func (m *transportMutex) Unlock() {
	m.handoffMu.Lock()
	for _, cleanup := range m.pending {
		cleanup()
	}
	m.pending = nil
	<-m.gate
	m.handoffMu.Unlock()
}

// runOrDefer performs mandatory state cleanup without waiting for the owner.
// Registration and gate release share handoffMu, so an action cannot be stranded
// after the last owner unlocks. Duplicate comparable keys coalesce while queued.
// Actions run with gate ownership; they must only update state, never perform
// I/O, wait, or acquire locks (including this mutex). No waiter goroutine exists.
func (m *transportMutex) runOrDefer(key any, cleanup func()) {
	m.init()
	m.handoffMu.Lock()
	select {
	case m.gate <- struct{}{}:
		m.handoffMu.Unlock()
		cleanup()
		m.Unlock()
	default:
		if m.pending == nil {
			m.pending = make(map[any]func())
		}
		m.pending[key] = cleanup
		m.handoffMu.Unlock()
	}
}

func (m *transportMutex) LockContext(ctx context.Context) error {
	m.init()
	if err := ctx.Err(); err != nil {
		return err
	}
	select {
	case m.gate <- struct{}{}:
		if err := ctx.Err(); err != nil {
			m.Unlock()
			return err
		}
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
