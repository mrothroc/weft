package cli

import (
	"context"
	"errors"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/daemonproto"
)

const workerCompleteMaxRetries = 1

type completeReplayKey struct{}

type completeReplay struct{ used int }

func (r *completeReplay) claim(ctx context.Context) bool {
	if r.used >= workerCompleteMaxRetries || ctx.Err() != nil {
		return false
	}
	r.used++
	return true
}

func (b *pluginWorkerBackend) completeWithReplay(ctx context.Context, params daemonproto.WorkerCompleteParams) error {
	if err := params.Result.ExecutionEvidence.Validate(); err != nil {
		return &executor.RunStateRecoveryError{Err: err}
	}
	ctx, cancel := context.WithTimeout(ctx, executor.TerminalDrainBudget)
	defer cancel()
	replay := new(completeReplay)
	ctx = context.WithValue(ctx, completeReplayKey{}, replay)
	if ctx.Err() != nil {
		return completePreSendError(ctx)
	}
	err := b.route(ctx, daemonproto.MethodWorkerComplete, params, nil)
	retry, noWrite := daemonproto.WorkerCompleteRetry(err)
	if !retry {
		return err
	}
	if !replay.claim(ctx) {
		if noWrite {
			return completePreSendError(ctx)
		}
		return err
	}
	repeated := b.route(ctx, daemonproto.MethodWorkerComplete, params, nil)
	if repeated == nil {
		return nil
	}
	if !noWrite {
		if errors.Is(repeated, executor.ErrLeaseLost) {
			err = errors.Join(err, repeated)
		}
		return &executor.TerminalReportError{Report: executor.TerminalReportComplete, Err: err}
	}
	if _, stillUnwritten := daemonproto.WorkerCompleteRetry(repeated); stillUnwritten {
		return completePreSendError(ctx)
	}
	return repeated
}

func completePreSendError(ctx context.Context) error {
	if loss := context.Cause(ctx); errors.Is(loss, executor.ErrLeaseLost) {
		return loss
	}
	binding, _ := executor.LeaseBindingFromContext(ctx)
	return executor.TerminalDeliveryBudgetExhausted(binding.TaskID)
}
