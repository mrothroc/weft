package dispatch

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	coreexecutor "wefthq.dev/weft/core/executor"

	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/transport"
)

// WorkflowStartStateRequest asks the active plugin where a dispatched workflow
// should start. Status and RecordedState are OPAQUE strings: the host never
// learns status or state names from this call, it only forwards them.
//
// The two fields are POINTERS so ABSENT and PRESENT-BUT-EMPTY stay
// distinguishable. Both the caller and the wire (daemonproto.
// WorkflowStartStateParams) preserve the distinction, because ADR 0015's
// consumers answer differently for each:
//
//   - Status nil  -> the host did not ask about a status. The plugin treats
//     this as a malformed ask.
//   - Status ""   -> a status was supplied and simply names no state. A
//     legitimate non-match, not an error.
//   - RecordedState nil -> the enqueue path; no prior escalation state.
//   - RecordedState ""  -> a redispatch whose stored state was empty.
type WorkflowStartStateRequest struct {
	AllowRecovery bool
	FreshAdhoc    bool
	Scheduler     *daemonproto.SchedulerDispatchSelection
	TaskID        string
	Status        *string
	RecordedState *string
}

// WorkflowStartStateAnswer is the plugin's MAPPED answer. Source says why the
// state was chosen (one of the daemonproto.WorkflowStartSource* values); the
// host logs it and does NOT branch on it.
//
// ProcessName is the identity of the definition the plugin ACTUALLY mapped
// against — a plugin-owned fact reported on the RESULT, never a host-supplied
// input (ADR 0015: the params and result carry no host-decided workflow
// identity). The host compares it with the definition it is enqueuing and
// refuses when the two cannot be shown to be the same. It is the RESOLVED
// definition's name, not the name either side requested: a tier-1/tier-2
// project file, or a provider entry whose declared name differs from its key,
// makes the requested name an unreliable proxy for what was resolved.
type WorkflowStartStateAnswer struct {
	Recovery        *daemonproto.StageRecovery
	RecoveryEnabled bool
	EntryChecked    bool
	StartState      string
	Source          string

	// ProcessName is the resolved definition's name (ProcessDefinition.Name).
	// Empty means the plugin reported no identity, which the host refuses:
	// inability to evaluate agreement is not a pass.
	ProcessName string
}

// WorkflowStartStateResolver is the neutral host-side surface for the
// status-to-start-state ask. It is deliberately a SEPARATE interface rather
// than a method on DispatchLifecycle: adding a method there would break every
// existing DispatchLifecycle implementation.
//
// It is nil-safe by construction — a nil resolver means "this host cannot ask",
// which is NOT the same as a plugin answering method_not_found. The consumers
// are the daemon dispatch paths: enqueue and redispatch both resolve their
// start state through applyPluginStartState, which asks this resolver and fails
// closed on a decline, a missing method, or an answer about another process.
//
// Protocol adapters implement this contract without importing a transport surface.
type WorkflowStartStateResolver interface {
	ResolveWorkflowStartState(ctx context.Context, req WorkflowStartStateRequest) (WorkflowStartStateAnswer, error)
}

// WorkflowStartStateOutcome classifies the result of an ask. The outcomes
// are distinct on purpose (ADR 0015): mapped / declined / method-absent /
// no-resolver. Collapsing any pair would let the host treat "the plugin has no
// such method" as "the plugin has no meaningful start state", which the
// fail-closed work must never do.
type WorkflowStartStateOutcome int

const (
	// WorkflowStartMapped: the plugin resolved a start state.
	WorkflowStartMapped WorkflowStartStateOutcome = iota

	// WorkflowStartDeclined: the plugin recognizes the method and refuses this
	// task (a status it does not own, or a workflow it cannot resolve).
	WorkflowStartDeclined

	// WorkflowStartNotImplemented: the plugin build ships the handler but its
	// real mapping has not landed. A distinguishable sentinel — never the same
	// as "no meaningful start state".
	WorkflowStartNotImplemented

	// WorkflowStartMethodAbsent: the plugin predates this method. There is NO
	// fallback for this class — no hint, no copying task.Status, no
	// compatibility window (ADR 0015). The host must fail closed and DISCLOSE
	// that it refused rather than infer.
	WorkflowStartMethodAbsent

	// WorkflowStartResolverUnavailable: this host has no resolver wired at all.
	// Distinct from the plugin-side absence: no ask was made.
	WorkflowStartResolverUnavailable

	// WorkflowStartProviderUnavailable is a retryable mapping-read failure.
	WorkflowStartProviderUnavailable
	// WorkflowStartTaskNotFound is a definitive missing-task answer.
	WorkflowStartTaskNotFound
	WorkflowStartEntryDeclined
)

// String renders the outcome for disclosure messages and logs.
func (o WorkflowStartStateOutcome) String() string {
	switch o {
	case WorkflowStartMapped:
		return "mapped"
	case WorkflowStartEntryDeclined:
		return "entry_declined"
	case WorkflowStartDeclined:
		return "declined"
	case WorkflowStartNotImplemented:
		return "not_implemented"
	case WorkflowStartMethodAbsent:
		return "method_absent"
	case WorkflowStartResolverUnavailable:
		return "resolver_unavailable"
	case WorkflowStartProviderUnavailable:
		return "provider_unavailable"
	case WorkflowStartTaskNotFound:
		return "task_not_found"
	default:
		return "unknown"
	}
}

// ClassifyWorkflowStartStateError maps a resolver error to an outcome. It is
// the ONE classification site so the host never re-derives the rule and never
// mistakes a bare NOT_FOUND (which this protocol also uses for a missing task)
// for a missing method.
//
// The method-absent rule matches THIS-method absence only: the protocol error's
// Details["error_kind"] must be method_not_found, or the code must be
// METHOD_NOT_FOUND / UNKNOWN_METHOD. A bare NOT_FOUND without that kind is NOT
// method-absent — it is some other failure that must be reported as-is.
func ClassifyWorkflowStartStateError(err error) (WorkflowStartStateOutcome, bool) {
	if err == nil {
		return WorkflowStartMapped, false
	}
	err = daemonproto.DecodeWorkflowStartStateError(err)
	var unavailable *daemonproto.WorkflowStartUnavailableError
	if errors.As(err, &unavailable) && unavailable != nil {
		return WorkflowStartProviderUnavailable, true
	}
	var missing *daemonproto.WorkflowStartTaskNotFoundError
	if errors.As(err, &missing) && missing != nil {
		return WorkflowStartTaskNotFound, true
	}
	var entry *daemonproto.WorkflowEntryDeclinedError
	if errors.As(err, &entry) && entry != nil {
		return WorkflowStartEntryDeclined, true
	}
	var pe *transport.ProtocolError
	if !errors.As(err, &pe) || pe == nil {
		return WorkflowStartMapped, false
	}
	kind, _ := pe.Details[daemonproto.ErrorKindDetailKey].(string)
	// A malformed new pair must not fall back to a conflicting legacy method code.
	if pe.Code == daemonproto.CodeWorkflowStartUnavailable || kind == daemonproto.ErrorKindWorkflowStartUnavailable || kind == daemonproto.ErrorKindWorkflowStartTaskNotFound {
		return WorkflowStartMapped, false
	}
	if kind == daemonproto.ErrorKindWorkflowStartDeclined {
		return WorkflowStartDeclined, true
	}
	if kind == daemonproto.ErrorKindWorkflowStartNotImplemented {
		return WorkflowStartNotImplemented, true
	}
	if kind == daemonproto.ErrorKindMethodNotFound || pe.Code == "METHOD_NOT_FOUND" || pe.Code == "UNKNOWN_METHOD" {
		return WorkflowStartMethodAbsent, true
	}
	return WorkflowStartMapped, false
}

// WorkflowStartStateDisclosure renders the operator-facing explanation for a
// non-mapped outcome. The refusal is DISCLOSED at runtime, not
// silent: an undisclosed fallback to host inference re-creates the defect
// ADR 0014/0015 exist to remove. Callers log this string; it names what was
// refused and what the host did instead.
func WorkflowStartStateDisclosure(outcome WorkflowStartStateOutcome, taskID string, err error) string {
	switch outcome {
	case WorkflowStartDeclined:
		return fmt.Sprintf("workflow_start_state declined for task %s; refusing to infer a start state from task status: %v", taskID, err)
	case WorkflowStartNotImplemented:
		return fmt.Sprintf("workflow_start_state not implemented by the active plugin for task %s; refusing to infer a start state from task status: %v", taskID, err)
	case WorkflowStartMethodAbsent:
		return fmt.Sprintf("active plugin does not implement workflow_start_state for task %s; no fallback is applied and no start state is inferred: %v", taskID, err)
	case WorkflowStartResolverUnavailable:
		return fmt.Sprintf("no workflow_start_state resolver is wired on this host; no ask was made for task %s", taskID)
	default:
		return ""
	}
}

const (
	workflowStartMaxAttempts    = 3
	workflowStartRetryBaseDelay = 100 * time.Millisecond
)

// resolveWorkflowStartStateWithRetry repeats only the read, under the original
// preparation context. Logging excludes provider diagnostics and request params.
func resolveWorkflowStartStateWithRetry(ctx context.Context, resolver WorkflowStartStateResolver, req WorkflowStartStateRequest, wait func(context.Context, time.Duration) error, delay func(time.Duration, int) time.Duration) (WorkflowStartStateAnswer, error) {
	var last error
	attempts := 0
	stop := func(cause error) (WorkflowStartStateAnswer, error) {
		slog.DebugContext(ctx, "workflow_start_state retry stopped", "method", daemonproto.MethodWorkflowStartState, "task_id", req.TaskID, "reason", "context_done", "attempts", attempts)
		return WorkflowStartStateAnswer{}, fmt.Errorf("workflow_start_state interrupted: %w", errors.Join(cause, last))
	}
	for attempt := 1; attempt <= workflowStartMaxAttempts; attempt++ {
		if err := ctx.Err(); err != nil {
			return stop(err)
		}
		attempts = attempt
		answer, err := resolver.ResolveWorkflowStartState(ctx, req)
		last = daemonproto.DecodeWorkflowStartStateError(err)
		if err := ctx.Err(); err != nil {
			return stop(err)
		}
		if last == nil {
			if attempt > 1 {
				slog.InfoContext(ctx, "workflow_start_state recovered", "method", daemonproto.MethodWorkflowStartState, "task_id", req.TaskID, "attempts", attempt)
			}
			return answer, nil
		}
		outcome, known := ClassifyWorkflowStartStateError(last)
		if !known || outcome != WorkflowStartProviderUnavailable {
			return WorkflowStartStateAnswer{}, last
		}
		if attempt == workflowStartMaxAttempts {
			slog.WarnContext(ctx, "workflow_start_state retries exhausted", "method", daemonproto.MethodWorkflowStartState, "task_id", req.TaskID, "outcome", outcome.String(), "attempts", attempt, "max_attempts", workflowStartMaxAttempts)
			return WorkflowStartStateAnswer{}, fmt.Errorf("provider unavailable after %d attempts: %w", attempt, last)
		}
		backoff := delay(workflowStartRetryBaseDelay, attempt)
		if deadline, ok := ctx.Deadline(); ok && time.Until(deadline) <= backoff {
			slog.WarnContext(ctx, "workflow_start_state retry stopped", "method", daemonproto.MethodWorkflowStartState, "task_id", req.TaskID, "outcome", outcome.String(), "attempts", attempts, "reason", "insufficient_deadline")
			return WorkflowStartStateAnswer{}, fmt.Errorf("provider unavailable: insufficient preparation deadline for retry: %w", last)
		}
		if err := ctx.Err(); err != nil {
			return stop(err)
		}
		slog.WarnContext(ctx, "workflow_start_state retrying", "method", daemonproto.MethodWorkflowStartState, "task_id", req.TaskID, "outcome", outcome.String(), "attempt", attempt, "next_attempt", attempt+1, "max_attempts", workflowStartMaxAttempts, "delay", backoff)
		if err := wait(ctx, backoff); err != nil {
			return stop(err)
		}
	}
	return WorkflowStartStateAnswer{}, last
}

// retryWorkflowStartState uses the shared core backoff and cancellation helpers.
func retryWorkflowStartState(ctx context.Context, resolver WorkflowStartStateResolver, req WorkflowStartStateRequest) (WorkflowStartStateAnswer, error) {
	return resolveWorkflowStartStateWithRetry(ctx, resolver, req, coreexecutor.WaitForRetryBackoff, coreexecutor.BackoffDelay)
}
