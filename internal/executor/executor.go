package executor

import (
	"context"
	"fmt"
	coreexecutor "wefthq.dev/weft/core/executor"
)

// Event is the interface for all executor protocol events.
type Event interface {
	Type() string
}

// Ensure all event types implement Event.
func (e ProgressEvent) Type() string { return string(ActionProgress) }
func (e CompleteEvent) Type() string { return string(ActionComplete) }
func (e FailedEvent) Type() string   { return string(ActionFailed) }
func (e EscalateEvent) Type() string { return string(ActionEscalate) }

// Executor is the interface for task execution backends.
//
// Execute takes a hydrated quest and the per-invocation workspace path, and
// returns a channel of events. The channel is closed when the executor
// finishes (success or failure).
//
// The workspace parameter is the lease's working directory: implementations
// should use it as the subprocess cwd and (where applicable) as the value of
// any explicit `--dir`-style flag, instead of inheriting the daemon's cwd.
// An empty workspace means "use the caller's inherited cwd" — supplied by
// callers that have no per-task workspace.
//
// Workspace flows in per Execute call rather than via mutable executor state
// so executor instances stay shape-agnostic and re-usable across leases.
// (This was established when the worker-profile shape was introduced.)
type Executor interface {
	Execute(ctx context.Context, workspace string, quest *Quest) (<-chan Event, error)
}

// InvocationSettings opts into resolved per-invocation settings. A nil value
// preserves the legacy recipe even when daemon defaults contain options.
type InvocationSettings struct{ Session *NativeSessionRequest }

// NativeSessionRequest is trusted invocation metadata, never an engine option
// or a serialized protocol event. Directory is a retained source-run directory;
// SourceRoot and RunID are the trusted inputs it must be derived from.
type NativeSessionRequest struct {
	Directory        string
	Principal        string
	PortabilityScope string
	SourceRoot       string
	RunID            string
	Resume           *coreexecutor.AffinitySession
}

func (s *InvocationSettings) Clone() *InvocationSettings {
	if s == nil {
		return nil
	}
	copy := *s
	if s.Session != nil {
		session := *s.Session
		copy.Session = &session
		if session.Resume != nil {
			resume := *session.Resume
			copy.Session.Resume = &resume
		}
	}
	return &copy
}

// NativeSessionEvent is an in-memory control emitted after subprocess drain and
// before completion. It does not extend the external stdio event schema.
type NativeSessionEvent struct {
	Session       coreexecutor.AffinitySession
	ReportedModel string
}

func (NativeSessionEvent) Type() string { return "native_session" }

// SessionResumeError refuses known incompatible/missing native context. Started
// failures are uncertain and never authorize retrying as a fresh invocation.
type SessionResumeError struct {
	Adapter string
	Reason  string
	Started bool
}

func (e *SessionResumeError) Error() string {
	return fmt.Sprintf("SESSION_RESUME_UNAVAILABLE: adapter=%s started=%t: %s", e.Adapter, e.Started, e.Reason)
}
