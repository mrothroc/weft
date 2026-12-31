package worker

import (
	"context"
	"errors"
	"github.com/google/uuid"
	"sync/atomic"
	"wefthq.dev/weft/core/executor"
	coreplugin "wefthq.dev/weft/core/plugin"
	"wefthq.dev/weft/core/plugin/transport"
)

func captureRunExecution(parent context.Context, lease *executor.TaskLease, release func(), adopt *LeaseHandle, hostAdhoc bool, observe func(context.Context, executor.LeaseLoss)) (*executor.TaskLease, *LeaseHandle, error) {
	if lease == nil {
		if release != nil {
			release()
		}
		return nil, nil, &RunAdmissionError{Cause: errors.New("missing lease")}
	}
	if err := executor.ValidateRunBindingForLease(*lease); err != nil {
		if release != nil {
			release()
		}
		return nil, nil, &RunAdmissionError{Cause: err}
	}
	if hostAdhoc && (adopt != nil || lease.Run.Placement != "adhoc") {
		if adopt == nil && release != nil {
			release()
		}
		return nil, nil, &RunAdmissionError{Cause: executor.ErrInvalidRunBinding}
	}
	copy := *lease
	if adopt != nil {
		if !adopt.binding.Run.Equal(copy.Run) || adopt.binding.Lease != copy.Run.Lease || adopt.binding.ExecutionID != copy.ExecutionID || adopt.binding.TaskID != copy.TaskID {
			return nil, nil, &RunAdmissionError{Cause: executor.ErrInvalidRunBinding}
		}
		return &copy, adopt, nil
	}
	if copy.ExecutionID == "" {
		copy.ExecutionID = uuid.NewString()
	}
	binding := executor.LeaseBinding{Run: copy.Run, ExecutionID: copy.ExecutionID, TaskID: copy.TaskID, Lease: copy.Run.Lease}
	parent = executor.WithLeaseBinding(parent, binding)
	var captured atomic.Pointer[LeaseHandle]
	h := newLeaseHandle(parent, binding, release, func(loss executor.LeaseLoss) {
		observed := parent
		if handle := captured.Load(); handle != nil {
			observed = context.WithValue(parent, leaseHandleKey{}, handle)
		}
		observe(observed, loss)
	})
	h.hostAdhoc = hostAdhoc
	if !hostAdhoc {
		h.ctx = transport.WithRequiredGateCredential(h.ctx)
	}
	h.taskToken = copy.TaskToken
	captured.Store(h)
	h.ctx = coreplugin.WithLeaseRootAuthority(h.ctx, h, coreplugin.LeaseRootCorrelation{RunID: binding.Run.RunID, ExecutionID: binding.ExecutionID, TaskID: binding.TaskID, Taskless: binding.Run.Placement == "adhoc" && binding.TaskID == ""})
	h.ctx = executor.WithLeaseLossGuard(context.WithValue(h.ctx, leaseHandleKey{}, h), h)
	return &copy, h, nil
}
func retireRunExecution(h *LeaseHandle) { h.Retire() }
