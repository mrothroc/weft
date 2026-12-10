package maintenance

import (
	"context"
	"errors"
	"path/filepath"
	"sync"

	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/internal/worker/runtimepath"
)

// Inactivity permits a new explicit lifetime, never new work through the old
// context. Other join errors must not be converted into fresh enrollment.
var errHostCohortInactive = errors.New("inactive host cohort")

type hostScopeKey struct{}

// Joined lifetimes share durable process evidence, but close their own intake.
// The final lifetime alone may finish the process record after caller-owned
// handles and finalizers have joined. The shared lease activity gate guards calls.
// Lock order is lifetime gate, lease activity gate, then enrollment file lock.
type hostLifetime struct {
	gate  chan struct{}
	lease *Lease
	refs  uint64
	open  uint64
}

type hostScope struct {
	lifetime  *hostLifetime
	root      string
	closed    bool
	finished  bool
	once      sync.Once
	finishErr error
}

func bindHostScope(ctx context.Context, lease *Lease, root string) (context.Context, func() error, error) {
	lifetime := &hostLifetime{lease: lease, refs: 1, open: 1, gate: make(chan struct{}, 1)}
	return scopeContext(ctx, &hostScope{lifetime: lifetime, root: root})
}

func scopeContext(ctx context.Context, scope *hostScope) (context.Context, func() error, error) {
	ctx = context.WithValue(ctx, hostCohortKey{}, scope.lifetime.lease)
	return context.WithValue(ctx, hostScopeKey{}, scope), scope.finish, nil
}

func joinHostScope(ctx context.Context, parent *hostScope, registry *Registry, root string, supplied ...runtimepath.Inputs) (context.Context, func() error, error) {
	lifetime := parent.lifetime
	if err := lifetime.lock(ctx); err != nil {
		return nil, nil, err
	}
	defer lifetime.unlock()
	if parent.closed || parent.finished || lifetime.refs == 0 || lifetime.open == 0 {
		return nil, nil, errHostCohortInactive
	}
	directory := ""
	if registry != nil {
		directory = registry.directory
	} else {
		var err error
		directory, err = hostDirectory(supplied...)
		if err != nil {
			return nil, nil, err
		}
	}
	if lifetime.refs == ^uint64(0) || lifetime.open == ^uint64(0) {
		return nil, nil, refuse("", "cohort lifetime counter exhausted")
	}
	// Even a known root must observe a newly published intent under the writer lock.
	if err := lifetime.lease.join(ctx, Interest{Root: root}, directory); err != nil {
		return nil, nil, err
	}
	lifetime.refs++
	lifetime.open++
	return scopeContext(ctx, &hostScope{lifetime: lifetime, root: root})
}

func (s *hostScope) closeIntake(ctx context.Context) error {
	lifetime := s.lifetime
	if err := lifetime.lock(ctx); err != nil {
		return err
	}
	defer lifetime.unlock()
	if !s.closed {
		s.closed = true
		lifetime.open--
	}
	if s.finished || lifetime.open != 0 {
		return nil
	}
	return lifetime.lease.CloseIntake(ctx)
}

func (l *hostLifetime) lock(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	select {
	case l.gate <- struct{}{}:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
func (l *hostLifetime) unlock() { <-l.gate }

func (s *hostScope) finish() error {
	s.once.Do(func() {
		ctx, cancel := context.WithTimeout(context.Background(), execproc.CLIWaitDelay)
		defer cancel()
		s.finishErr = s.release(ctx)
		reportHostFinish(s.lifetime.lease, s.finishErr)
	})
	return s.finishErr
}

func (s *hostScope) release(ctx context.Context) error {
	lifetime := s.lifetime
	if err := lifetime.lock(ctx); err != nil {
		return err
	}
	if !s.closed {
		s.closed = true
		lifetime.open--
	}
	s.finished = true
	lifetime.refs--
	last := lifetime.refs == 0
	closeRemaining := !last && lifetime.open == 0
	var err error
	if closeRemaining {
		err = lifetime.lease.CloseIntake(ctx)
	}
	lifetime.unlock()
	if last {
		return lifetime.lease.finishJoined(ctx)
	}
	return err
}

func (s *hostScope) enter(ctx context.Context, root string) (func() error, error) {
	lifetime := s.lifetime
	if err := lifetime.lock(ctx); err != nil {
		return nil, err
	}
	defer lifetime.unlock()
	if s.closed || s.finished {
		return nil, refuse("", "cohort lifetime closed")
	}
	if root == "" {
		root = s.root
	}
	root, err := filepath.Abs(root)
	if err != nil {
		return nil, err
	}
	return lifetime.lease.Enter(ctx, Interest{Root: root})
}
