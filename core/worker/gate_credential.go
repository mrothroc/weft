package worker

import (
	"context"
	"errors"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
	"wefthq.dev/weft/core/plugin/transport"
)

type delegatedGateRunner interface {
	RunGatesWithCredential(context.Context, []string, gate.StageOutput, transport.GateCredentialReader) (*gate.RunResult, error)
}

func (h *LeaseHandle) readGateCredential(ctx context.Context) (*transport.GateExecutionCredential, time.Time, context.Context, error) {
	binding, ok := executor.LeaseBindingFromContext(ctx)
	if h.hostAdhoc || h.binding.Run.Placement != "pool" || !ok || !binding.Equal(h.binding) {
		return nil, time.Time{}, nil, nil
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if err := h.checkLocked(); err != nil {
		if !errors.Is(err, executor.ErrLeaseLost) {
			err = transport.GateCredentialUnavailable()
		}
		return nil, time.Time{}, nil, err
	}
	now := time.Now
	if h.authorityNow != nil {
		now = h.authorityNow
	}
	if h.outcome.Accepted() || h.ordinaryContext.Err() != nil || !now().Before(h.authorityDeadline) {
		return nil, time.Time{}, nil, transport.GateCredentialUnavailable()
	}
	if h.taskToken == "" {
		return nil, time.Time{}, nil, nil
	}
	if err := ctx.Err(); err != nil {
		return nil, time.Time{}, nil, err
	}
	if err := h.parent.Err(); err != nil {
		return nil, time.Time{}, nil, err
	}
	return transport.NewGateExecutionCredential(h.binding.TaskID, h.taskToken), h.authorityDeadline, h.ordinaryContext, nil
}
