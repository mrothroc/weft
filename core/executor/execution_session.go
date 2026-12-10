package executor

import (
	"context"
	"time"
)

// StageExecution is an invocation-local resolution of the frozen contract.
// It is never a wire request or a source of lease authority.
type StageExecution struct {
	ExecutionTimeout                         time.Duration
	Engine, Adapter, Model, Sandbox, WorkDir string
	Options                                  map[string]string
	Session                                  *StageSession
}

// StageSession carries the run's trusted source root and original RunID beside
// the retained Directory, so native preparation recomputes the locator with
// RetainedSessionDirectory instead of trusting the supplied path.
type StageSession struct {
	Directory, Principal, PortabilityScope string
	SourceRoot, RunID                      string
	Resume                                 *AffinitySession
}

type SessionContinuityError struct {
	Reason, Message string
	Err             error
}

func (e *SessionContinuityError) Error() string {
	if e.Message != "" {
		return e.Reason + ": " + e.Message
	}
	return e.Reason
}
func (e *SessionContinuityError) Unwrap() error { return e.Err }

type sessionObserverKey struct{}
type SessionObserver func(context.Context, AffinitySession) error

func WithSessionObserver(ctx context.Context, observe SessionObserver) context.Context {
	return context.WithValue(ctx, sessionObserverKey{}, observe)
}
func observeSession(ctx context.Context, session AffinitySession) error {
	observe, ok := ctx.Value(sessionObserverKey{}).(SessionObserver)
	if !ok || observe == nil {
		return &SessionContinuityError{Reason: "SESSION_OBSERVER_UNAVAILABLE"}
	}
	return observe(ctx, session)
}
