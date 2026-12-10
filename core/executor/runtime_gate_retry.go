package executor

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"wefthq.dev/weft/core/gate"
)

// Gate retry configuration for transient gate timeout errors.
const (
	// DefaultGateRetryMax is the maximum number of retry attempts for
	// gate timeout errors (context.DeadlineExceeded or TIMEOUT protocol).
	DefaultGateRetryMax = 3

	// DefaultGateRetryBaseDelay is the initial backoff delay for gate retries.
	// Subsequent retries double this value (exponential backoff: 10s, 20s, 40s).
	// Longer than executor retry (5s) because gate timeouts indicate a genuinely
	// slow backend, not just rate limiting.
	DefaultGateRetryBaseDelay = 10 * time.Second
)

// errGateRetryExhausted is a sentinel error indicating that all gate retry
// attempts were exhausted due to repeated timeouts.
var errGateRetryExhausted = errors.New("gate retry budget exhausted")

// SetGateRetryConfig configures the gate timeout retry budget and base delay.
// Non-positive values use the defaults. Must be called before Run.
func (r *RunnerRuntime) SetGateRetryConfig(max int, baseDelay time.Duration) {
	r.gateRetryMax = max
	r.gateRetryBaseDelay = baseDelay
}

// getGateRetryMax returns the effective gate retry budget.
func (r *RunnerRuntime) getGateRetryMax() int {
	if r.gateRetryMax > 0 {
		return r.gateRetryMax
	}
	return DefaultGateRetryMax
}

// getGateRetryBaseDelay returns the effective gate retry base delay.
func (r *RunnerRuntime) getGateRetryBaseDelay() time.Duration {
	if r.gateRetryBaseDelay > 0 {
		return r.gateRetryBaseDelay
	}
	return DefaultGateRetryBaseDelay
}

// retryGate wraps a gate evaluation call with timeout retry logic. If RunGates
// returns a gate-specific timeout, it saves a checkpoint and retries with
// exponential backoff. Gate retries do NOT consume the revision budget.
//
// Returns:
//   - (*gate.RunResult, nil) on success (gate evaluated, may be accepted or rejected)
//   - (nil, errGateRetryExhausted) when all retries are exhausted
//   - (nil, err) for non-timeout errors (propagated to caller)
func (r *RunnerRuntime) retryGate(ctx context.Context, output gate.StageOutput) (*gate.RunResult, error) {
	// Root flat ephemeral evidence in the actual allocation, preserving the
	// engine artifact and its non-managed run-evidence classification.
	r.mu.RLock()
	ws := r.workspace
	r.mu.RUnlock()
	if ws != nil && ws.ephemeralRoot {
		output.Data = map[string]any{
			"root": ws.RootDir, "task_id": r.lease.TaskID, "artifact": output.Data,
		}
	}
	// Identity is persisted once per dispatch; timeout retries reuse it.
	r.mu.RLock()
	store := r.checkpointStore
	r.mu.RUnlock()
	ctx, dispatch, err := r.invocations.BeginDispatch(ctx, GateDispatchRequest{
		Store: store, TaskID: r.lease.TaskID, RunID: r.lease.Run.RunID, State: string(StateGate),
		GateNames: r.lease.Contract.GateNames, Input: MarshalStageOutputData(r.lease.TaskID, output.Data),
		Save: func(ctx context.Context) bool { return r.saveCheckpoint(ctx, output) },
	})
	if err != nil {
		return nil, err
	}
	gateResult, err := r.gateRunner.RunGates(ctx, r.lease.Contract.GateNames, output)
	err = dispatch.Finish(ctx, err)
	var blocked *GateInvocationBlockedError
	if errors.As(err, &blocked) {
		return nil, err
	}
	// A capture deadline is recovery, never a loss or provider timeout: it
	// forbids further reports and destructive cleanup.
	var workspaceRecovery *WorkspaceResultRecoveryError
	if errors.As(err, &workspaceRecovery) {
		return nil, err
	}
	if loss := CheckRunAuthority(ctx, err); loss != nil {
		return nil, loss
	}
	if err == nil {
		return gateResult, nil
	}

	// Check if this is a gate timeout (not parent context cancellation).
	if !IsGateTimeout(ctx, err) {
		return nil, err
	}

	maxRetries := r.getGateRetryMax()
	baseDelay := r.getGateRetryBaseDelay()

	for retryAttempt := 1; retryAttempt <= maxRetries; retryAttempt++ {
		// Save checkpoint before sleeping so retry state survives restarts.
		r.saveGateRetryCheckpoint(ctx, output, retryAttempt)

		delay := BackoffDelay(baseDelay, retryAttempt)

		slog.Warn("gate timeout, retrying",
			"task_id", r.lease.TaskID,
			"attempt", retryAttempt,
			"max_retries", maxRetries,
			"delay", delay,
			"error", err,
		)
		if err := ReportProgress(ctx, r.taskSource, r.lease.LeaseToken,
			NormalizeProgressPercent(r.lastProgressPct()),
			fmt.Sprintf("Gate timeout, retrying (attempt %d/%d, waiting %s)", retryAttempt, maxRetries, delay)); err != nil {
			return nil, err
		}

		if err := r.retryWaitFunc(ctx, delay); err != nil {
			return nil, err
		}

		if loss := CheckRunAuthority(ctx, nil); loss != nil {
			return nil, loss
		}
		gateResult, err = r.gateRunner.RunGates(ctx, r.lease.Contract.GateNames, output)
		err = dispatch.Finish(ctx, err)
		if errors.As(err, &blocked) {
			return nil, err
		}
		if errors.As(err, &workspaceRecovery) {
			return nil, err
		}
		if loss := CheckRunAuthority(ctx, err); loss != nil {
			return nil, loss
		}
		if err == nil {
			return gateResult, nil
		}
		if !IsGateTimeout(ctx, err) {
			return nil, err
		}
	}

	return nil, fmt.Errorf("%w: %w", errGateRetryExhausted, err)
}

// saveGateRetryCheckpoint saves a checkpoint with the gate retry count before
// each retry attempt. This allows backoff state to survive worker restarts.
func (r *RunnerRuntime) saveGateRetryCheckpoint(ctx context.Context, output gate.StageOutput, retryCount int) {
	if CheckRunAuthority(ctx, nil) != nil {
		return
	}
	r.mu.RLock()
	store := r.checkpointStore
	var passedGates []gate.GateResult
	for _, run := range r.gateHistory {
		for _, gr := range run.Results {
			if gr.PermitsAdvance() {
				passedGates = append(passedGates, gr)
			}
		}
	}
	wsPath := ""
	if r.workspace != nil {
		wsPath = r.workspace.RootDir
	}
	r.mu.RUnlock()

	if store == nil {
		return
	}

	invocations := r.invocations.Pending()
	checkpoint := BuildGateCheckpoint(GateCheckpointParams{
		TaskID:          r.lease.TaskID,
		LeaseGeneration: r.lease.LeaseGeneration,
		ExecutionID:     r.lease.ExecutionID,
		LeaseToken:      r.lease.LeaseToken,
		WorkspacePath:   wsPath,
		RequiredEngine:  r.lease.RequiredEngine,
		Model:           r.lease.Contract.Model,
		PassedGates:     passedGates,
		StageOutputData: output.Data,
		RetryCount:      retryCount,
		GateNames:       r.lease.Contract.GateNames,
		Invocations:     invocations,
	})
	if SaveWorkspaceCheckpointMetered(ctx, store, checkpoint, r.workspaceRecovery) {
		r.invocations.Acknowledge(invocations)
	}
}
