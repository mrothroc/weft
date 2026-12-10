// Package observations translates legacy fixture observations into provider hooks.
// It has no dispatch dependency, so dispatch's internal tests can share it too.
package observations

import (
	"context"
	"encoding/json"
	"errors"

	"wefthq.dev/weft/core/plugin/daemonproto"
	hostproto "wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/internal/testutil/receiptprovider"
)

// SessionBegin matches the legacy neutral begin port without importing its owner.
// Structural constraints keep the conversion compile-checked across test packages.
type sessionBegin = struct {
	AgentID         string
	TaskID          string
	RepoRoot        string
	ExecutionSource string
	ReleaseID       string
	Metadata        map[string]string
}
type SessionBegin interface{ ~sessionBegin }

type sessionRecord = struct {
	ID      string
	Resumed *bool
}
type SessionRecord interface{ ~sessionRecord }

type SessionOptions struct {
	Abandon       bool
	OmitReleaseID bool
	NilMessage    string
}

// WithSessions retains the caller's other hooks. Abandon replaces the previous
// apply observer, matching the legacy session fixture's installation order.
func WithSessions[B SessionBegin, R SessionRecord](hooks receiptprovider.Hooks, begin func(context.Context, B) (*R, error), end func(context.Context, string, string) error, opts SessionOptions) receiptprovider.Hooks {
	hooks.Reserve = func(ctx context.Context, p daemonproto.DispatchSessionBegin) (string, error) {
		b := sessionBegin{p.AgentID, p.TaskID, p.RepoRoot, "daemon." + p.ExecutionSource, p.ReleaseID, p.Metadata}
		if opts.OmitReleaseID {
			b.ReleaseID = ""
		}
		r, err := begin(ctx, B(b))
		if err != nil {
			return "", err
		}
		if r == nil {
			message := opts.NilMessage
			if message == "" {
				message = "fixture returned no reserved session"
			}
			return "", errors.New(message)
		}
		return sessionRecord(*r).ID, nil
	}
	hooks.Release = func(ctx context.Context, id string) error { return end(ctx, id, "abandoned") }
	if opts.Abandon {
		hooks.Apply = func(ctx context.Context, p daemonproto.DispatchLifecycleApplyParams) error {
			if p.Command.Kind == "abandon" {
				return end(ctx, p.Binding.SessionID, "abandoned")
			}
			return nil
		}
	}
	return hooks
}

type Lifecycle interface {
	ReopenForRedispatch(context.Context, string, string, string) error
	RestoreEscalated(context.Context, string, string) error
}

// WithLifecycle overlays task observations, delegating other commands to the
// installed session/fault hook without recording a second provider effect.
func WithLifecycle(hooks receiptprovider.Hooks, lifecycle Lifecycle) receiptprovider.Hooks {
	if lifecycle == nil {
		return hooks
	}
	previous := hooks.Apply
	hooks.Apply = func(ctx context.Context, p daemonproto.DispatchLifecycleApplyParams) error {
		switch p.Command.Kind {
		case "reopen":
			return lifecycle.ReopenForRedispatch(ctx, p.Binding.TaskID, *p.Command.Reason, *p.Command.Actor)
		case "restore":
			return lifecycle.RestoreEscalated(ctx, p.Binding.TaskID, *p.Command.Reason)
		}
		if previous != nil {
			return previous(ctx, p)
		}
		return nil
	}
	return hooks
}

type SubmitOptions[R any] struct {
	Before   func()
	Decorate func(*R, string)
}

// Submit preserves the before-decode observation point and leaves optional
// request decoration to the caller; decoding and delivery have one implementation.
func Submit[R any](submit func(context.Context, R) error, opts SubmitOptions[R]) func(context.Context, hostproto.EnqueueParams) error {
	return func(ctx context.Context, p hostproto.EnqueueParams) error {
		if opts.Before != nil {
			opts.Before()
		}
		var request R
		if err := json.Unmarshal(p.Request, &request); err != nil {
			return err
		}
		if opts.Decorate != nil {
			opts.Decorate(&request, p.ExpectedDedupNamespaceID)
		}
		return submit(ctx, request)
	}
}
