package executor

import (
	"context"
	"time"

	"wefthq.dev/weft/core/execproc"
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

type freshLaunchKey struct{}
type freshLaunch struct {
	principal string
	nonce     string
	observe   func(context.Context, string) error
}

// WithFreshLaunch scopes the restricted head and its required sink to one visit.
func WithFreshLaunch(ctx context.Context, principal string, observe func(context.Context, string) error) context.Context {
	return context.WithValue(ctx, freshLaunchKey{}, &freshLaunch{principal: principal, observe: observe})
}

func FreshLaunchPrincipal(ctx context.Context) string {
	if f, _ := ctx.Value(freshLaunchKey{}).(*freshLaunch); f != nil {
		return f.principal
	}
	return ""
}

// ConfirmFreshLaunch is called synchronously by the adapter before sending completion.
func ConfirmFreshLaunch(ctx context.Context) {
	if f, _ := ctx.Value(freshLaunchKey{}).(*freshLaunch); f != nil && execproc.HasProcessObserver(ctx) {
		f.nonce = AttemptDrainFromContext(ctx).freshLaunchNonce()
	}
}

// FinishFreshLaunch runs after successful execution and before artifact publication.
func FinishFreshLaunch(ctx context.Context) error {
	f, _ := ctx.Value(freshLaunchKey{}).(*freshLaunch)
	if f == nil {
		return nil
	}
	if f.nonce == "" || f.observe == nil || f.nonce != AttemptDrainFromContext(ctx).freshLaunchNonce() {
		return &SessionContinuityError{Reason: "STAGE_IDENTITY_UNAVAILABLE"}
	}
	return f.observe(ctx, f.nonce)
}
