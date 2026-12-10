package pluginserver

import (
	"context"
	"errors"
	"reflect"
	"time"

	"wefthq.dev/weft/core/executor"
	coreproto "wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/transport"
	"wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/internal/daemon/runstate"
)

// The campaign bounds admission of extra attempts, never callback permission.
type mutationCampaign struct {
	active bool
	until  time.Time
	extra  int
}

func (c *mutationCampaign) admit(ctx context.Context, now time.Time) bool {
	return ctx.Err() == nil && (!c.active || now.Before(c.until))
}

func (c *mutationCampaign) next(ctx context.Context, now time.Time) (time.Duration, bool) {
	if !c.active {
		c.active = true
		c.until = now.Add(250 * time.Millisecond)
		if deadline, ok := ctx.Deadline(); ok && deadline.Before(c.until) {
			c.until = deadline
		}
	}
	if !c.admit(ctx, now) || c.extra >= 3 {
		return 0, false
	}
	delay := (10 * time.Millisecond) << c.extra
	if !now.Add(delay).Before(c.until) {
		return 0, false
	}
	c.extra++
	return delay, true
}

func waitMutationRetry(ctx context.Context, delay time.Duration) error {
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

func mutationCallbackReplayable(kind string, params any) bool {
	switch kind {
	case "progress", "complete", "fail", "escalate":
		return true
	case "run_state":
		p, ok := params.(*coreproto.WorkerRunStateParams)
		return ok && p != nil && (p.Operation == "context" || p.Operation == "load" || p.Operation == "lookup")
	default:
		return false
	}
}

// revalidateMutation reads current root state against an immutable capture.
// It holds only the existing backend mutex, never a store or callback wait.
func (b *daemonWorkerBackend) revalidateMutation(fixed *workerBinding, capture workerExecution) error {
	b.mu.Lock()
	current, known := b.executions[capture.binding.ExecutionID]
	valid := known && b.registered && b.binding == fixed &&
		current.binding.Equal(capture.binding) && current.workerID == capture.workerID &&
		current.root == capture.root && current.storageRef == capture.storageRef && current.lost == ""
	b.mu.Unlock()
	if valid {
		return nil
	}
	return coreproto.LeaseLossError(executor.LeaseLoss{ExecutionID: capture.binding.ExecutionID, TaskID: capture.binding.TaskID, Lease: capture.binding.Lease, Reason: executor.LeaseLossOwnerMismatch})
}

// retainMutationCause preserves the selected wire envelope and causal evidence
// separately. In particular, a bare INTERNAL is never proof of store busy.
func retainMutationCause(selected, cause error) error {
	if cause == nil {
		return selected
	}
	var wire *transport.ProtocolError
	if errors.As(selected, &wire) && wire != nil {
		var prior *workerProtocolCause
		if errors.As(selected, &prior) && prior != nil {
			cause = errors.Join(prior.cause, cause)
		}
		return retainWorkerProtocolCause(wire, cause)
	}
	return errors.Join(selected, cause)
}

func mutationFailure(kind string, err, reportErr, earlier error) error {
	// Absence is expected at first stage start or terminal preparation with
	// nothing to close. Bypass renewal diagnostics so encodePoolRunStateError
	// in handleRunState can return NOT_FOUND / run_state_not_found without a
	// lease-provider warning.
	if kind == "run_state" && reportErr == nil && errors.Is(err, runstate.ErrNotFound) {
		return retainMutationCause(err, earlier)
	}
	return retainMutationCause(encodeRenewalLoss("mutation", err), errors.Join(reportErr, earlier))
}

// mutationStoreCause removes only provider-owned, non-refusal wire metadata.
// Refusals, loss and unknown bare envelopes remain causal replay vetoes.
func mutationStoreCause(err error) error {
	return mutationStoreCauseAt(err, 0)
}

func mutationStoreCauseAt(err error, depth int) error {
	if err == nil || depth > 64 {
		return err
	}
	value := reflect.ValueOf(err)
	switch value.Kind() {
	case reflect.Chan, reflect.Func, reflect.Interface, reflect.Map, reflect.Pointer, reflect.Slice:
		if value.IsNil() {
			return err
		}
	}
	if owned, ok := err.(*workerProtocolCause); ok {
		if owned == nil || owned.ProtocolError == nil || owned.cause == nil {
			return err
		}
		if owned.ErrorKind() == "" && (owned.Code == "INTERNAL" || owned.Code == daemonproto.CodeReportUnavailable) {
			return mutationStoreCauseAt(owned.cause, depth+1)
		}
		return err
	}
	switch e := err.(type) {
	case interface{ Unwrap() []error }:
		children := e.Unwrap()
		if len(children) == 0 {
			return err
		}
		causes := make([]error, 0, len(children))
		for _, child := range children {
			if child == nil {
				return err
			}
			causes = append(causes, mutationStoreCauseAt(child, depth+1))
		}
		return errors.Join(causes...)
	case interface{ Unwrap() error }:
		// A coded wrapper is itself evidence, including permanent codes.
		if _, coded := err.(interface{ Code() int }); coded {
			return err
		}
		if _, lost := err.(*executor.LeaseLostError); lost {
			return err
		}
		if child := e.Unwrap(); child != nil {
			return mutationStoreCauseAt(child, depth+1)
		}
		return err
	default:
		return err
	}
}
