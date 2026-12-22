package dispatch

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/transport"
)

// PoolOptionsResolver is an optional read on the selected daemon. Declaration
// is local. Keep the original bytes and error evidence for strict decoding.
type PoolOptionsResolver interface {
	DeclaresPoolOptions() bool
	ResolvePoolOptions(context.Context, json.RawMessage) (json.RawMessage, error)
}

var errPoolOptions = errors.New("pool option resolution failed")

func checkResolutionContext(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	deadline, ok := ctx.Deadline()
	if !ok {
		return errPoolOptions
	}
	if !time.Now().Before(deadline) {
		return context.DeadlineExceeded
	}
	return nil
}

func resolvePoolOptions(ctx context.Context, port PoolOptionsResolver, target string, options map[string]string) (map[string]string, error) {
	mode := daemonproto.DispatchModePoll
	if isPushTarget(target) {
		mode = daemonproto.DispatchModePush
	}
	if options == nil {
		options = map[string]string{}
	}
	raw, err := json.Marshal(daemonproto.ResolvePoolOptionsParams{Version: daemonproto.ResolvePoolOptionsVersion, Mode: mode, ProviderOptions: options})
	if err != nil {
		return nil, errPoolOptions
	}
	expected, err := daemonproto.DecodeResolvePoolOptionsParams(raw)
	if err != nil {
		return nil, errPoolOptions
	}
	if err = checkResolutionContext(ctx); err != nil {
		return nil, err
	}
	reply, err := port.ResolvePoolOptions(ctx, raw)
	var restart interface{ DaemonRestartRequired() bool }
	if errors.As(err, &restart) && restart.DaemonRestartRequired() {
		return nil, err
	}
	if ctxErr := checkResolutionContext(ctx); ctxErr != nil {
		return nil, ctxErr
	}
	if err != nil {
		var pe *transport.ProtocolError
		switch {
		case errors.Is(err, context.Canceled):
			return nil, context.Canceled
		case errors.Is(err, context.DeadlineExceeded):
			return nil, context.DeadlineExceeded
		case errors.As(err, &pe):
			if refusal, e := daemonproto.DecodeResolvePoolOptionsRefusal(pe); e == nil {
				return nil, rejectedSubmission(&guardedRefusalDiagnostic{kind: refusal.ErrorKind, reason: refusal.Reason})
			}
		}
		return nil, errPoolOptions
	}
	// The decoder proves exact caller preservation and bounds the complete map.
	result, err := daemonproto.DecodeResolvePoolOptionsResult(reply, expected)
	if err != nil {
		return nil, errPoolOptions
	}
	return cloneOptions(result.ProviderOptions), nil
}
