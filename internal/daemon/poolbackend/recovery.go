package poolbackend

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	coord "wefthq.dev/weft/core/plugin/poolcoordproto"
	"wefthq.dev/weft/internal/daemon/escalation"
	"wefthq.dev/weft/internal/daemon/poolstore"
)

// runnerTerminalKey is the core terminal operation key for a runner-reported outcome.
const runnerTerminalKey = "runner-terminal"

// RecoveryReport counts how one scan resolved the unsettled effect intents.
// Settled intents recorded the provider's applied or refused receipt;
// Cancelled intents were withdrawn because the provider never consumed them;
// Fenced intents still have an unknown provider outcome and stay pending, so
// they keep fencing their run until a later scan resolves them.
type RecoveryReport struct {
	Settled, Cancelled, Fenced int
}

type recoveryOutcome int

const (
	recoverySettled recoveryOutcome = iota
	recoveryCancelled
	recoveryFenced
	// recoveryInterrupted leaves an intent pending, uncounted, because the
	// scan's own context ended; Recover reports the context error instead.
	recoveryInterrupted
)

// Recover resolves every unsettled effect intent left by a lost reply or a
// crash. Each intent is resolved through its original, witnessed identity: the
// provider is asked what happened to that exact operation, and the answer is
// recorded through the same core transition the live verb uses. An intent the
// provider never consumed is replayed when core already committed its
// authority (a terminal outcome or a release) and cancelled otherwise. An
// unreachable provider is not an error: the intent stays pending as the fence.
// A scan whose context ends reports that error and leaves the rest pending.
func (c *Coordination) Recover(ctx context.Context) (RecoveryReport, error) {
	var report RecoveryReport
	pending, err := c.Store.ListUnsettled(ctx)
	if err != nil {
		return report, err
	}
	var errs []error
	for _, record := range pending {
		outcome, err := c.recoverIntent(ctx, record)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		switch outcome {
		case recoverySettled:
			report.Settled++
		case recoveryCancelled:
			report.Cancelled++
		case recoveryFenced:
			report.Fenced++
		}
	}
	if err := ctx.Err(); err != nil {
		errs = append(errs, err)
	}
	return report, errors.Join(errs...)
}

func (c *Coordination) recoverIntent(ctx context.Context, record poolstore.OperationRecord) (recoveryOutcome, error) {
	cmd, err := commandFrom(record)
	if err != nil {
		return recoveryFenced, err
	}
	if record.Request.Execution == nil {
		return recoveryFenced, fmt.Errorf("%w: effect intent %s has no execution", poolstore.ErrInvalid, cmd.Ref.OperationID)
	}
	scan := ctx
	if cmd.Ref.Kind == coord.KindEscalate {
		var cancel context.CancelFunc
		ctx, cancel = escalation.WithInboxBudget(ctx)
		defer cancel()
	}
	receipt, err := c.Inspect(ctx, cmd.Ref)
	if err != nil {
		return unreachable(scan), nil
	}
	if receipt.Disposition == coord.Absent {
		if replayable(cmd.Ref.Kind) {
			receipt, err = c.Apply(ctx, cmd)
		} else {
			receipt, err = c.Cancel(ctx, cmd.Ref)
		}
		if err != nil {
			return unreachable(scan), nil
		}
	}
	if err := c.settle(ctx, record, cmd, receipt); err != nil {
		return recoveryFenced, err
	}
	if receipt.Disposition == coord.Cancelled {
		return recoveryCancelled, nil
	}
	return recoverySettled, nil
}

// unreachable classifies a provider call that returned no receipt: the intent
// stays pending either way, but only a live scan counts it as fenced.
func unreachable(ctx context.Context) recoveryOutcome {
	if ctx.Err() != nil {
		return recoveryInterrupted
	}
	return recoveryFenced
}

// replayable reports whether an unconsumed intent carries authority core has
// already committed, so recovery delivers it instead of withdrawing it.
func replayable(kind coord.PoolKind) bool {
	switch kind {
	case coord.KindComplete, coord.KindFail, coord.KindEscalate, coord.KindRelease:
		return true
	}
	return false
}

// settle records a receipt for a frozen intent through its verb's own transition.
func (c *Coordination) settle(ctx context.Context, record poolstore.OperationRecord, cmd coord.PoolCommand, receipt coord.PoolReceipt) error {
	switch cmd.Ref.Kind {
	case coord.KindLock:
		return c.settleLock(ctx, record, receipt)
	case coord.KindAck:
		return c.settleAck(ctx, record, receipt)
	case coord.KindProgress:
		return c.settleOperation(ctx, record, receipt)
	case coord.KindRelease:
		return c.settleRelease(ctx, record, receipt)
	case coord.KindComplete, coord.KindFail, coord.KindEscalate:
		req, lock, err := terminalRequest(record, cmd)
		if err != nil {
			return err
		}
		return c.settleTerminal(ctx, record, receipt, req, lock)
	}
	return fmt.Errorf("%w: effect intent kind %q has no recovery transition", poolstore.ErrInvalid, cmd.Ref.Kind)
}

// terminalRequest rebuilds the core terminal request from the frozen command,
// which carries the runner's outcome, its drain evidence and the lock it held.
func terminalRequest(record poolstore.OperationRecord, cmd coord.PoolCommand) (poolstore.TerminalRequest, coord.ReceiptRef, error) {
	req := poolstore.TerminalRequest{ExecutionRef: *record.Request.Execution, OperationKey: runnerTerminalKey}
	var payload any
	var lock coord.ReceiptRef
	switch {
	case cmd.Ref.Kind == coord.KindComplete && cmd.Complete != nil:
		req.Kind, payload, lock = poolstore.TerminalComplete, cmd.Complete.Result, cmd.Complete.Lock
		req.ResultRef, req.Drain = cmd.Complete.Result.WorkspaceResultRef, &cmd.Complete.Drain
	case cmd.Ref.Kind == coord.KindFail && cmd.Fail != nil:
		req.Kind, payload, lock, req.Drain = poolstore.TerminalFail, cmd.Fail.Reason, cmd.Fail.Lock, &cmd.Fail.Drain
	case cmd.Ref.Kind == coord.KindEscalate && cmd.Escalate != nil:
		req.Kind, payload, lock, req.Drain = poolstore.TerminalEscalate, cmd.Escalate.Event, cmd.Escalate.Lock, &cmd.Escalate.Drain
	default:
		return req, lock, fmt.Errorf("%w: terminal intent %s has no %s arm", poolstore.ErrInvalid, cmd.Ref.OperationID, cmd.Ref.Kind)
	}
	raw, err := json.Marshal(payload)
	req.Result = raw
	return req, lock, err
}
