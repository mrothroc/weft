package poolbackend

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"wefthq.dev/weft/core/plugin/daemonproto"
	coord "wefthq.dev/weft/core/plugin/poolcoordproto"
	"wefthq.dev/weft/core/timefmt"
	host "wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/internal/daemon/dispatch"
	"wefthq.dev/weft/internal/daemon/poolstore"
)

type SubmissionProvider interface {
	dispatch.GuardedProvider
	dispatch.RunContractProvider
	dispatch.LifecycleContractProvider
	dispatch.SubmissionDedupProvider
	dispatch.PoolAdmissionChecker
	ValidateExecutionContract(context.Context, dispatch.EnqueueRequest) error
}

// Submission delegates preparation to the provider and uses the host pool for
// the guarded placement. It is only constructed by the injected composition.
type Submission struct {
	SubmissionProvider
	Coordination *Coordination
	Target       string
	Executors    func() []string
}

func (s Submission) SubmitTask(context.Context, dispatch.EnqueueRequest) error {
	return &TaskCoordinationRequiredError{}
}

func (s Submission) LifecycleBackend(ctx context.Context) (daemonproto.DispatchLifecycleBackend, error) {
	backend, err := s.SubmissionProvider.LifecycleBackend(ctx)
	if err != nil {
		return nil, err
	}
	return poolLifecycle{backend, s}, nil
}

type poolLifecycle struct {
	daemonproto.DispatchLifecycleBackend
	submission Submission
}

func (p poolLifecycle) Read(ctx context.Context, req daemonproto.DispatchLifecycleReadParams) (daemonproto.DispatchLifecycleReadResult, error) {
	read, err := p.DispatchLifecycleBackend.Read(ctx, req)
	if err != nil || read.Phase != "accepted" {
		return read, err
	}
	c := p.submission.Coordination
	run, err := c.Store.InspectOccurrence(ctx, req.Binding.ProviderAdmissionKey)
	if err != nil {
		return daemonproto.DispatchLifecycleReadResult{}, err
	}
	record, err := c.Store.EffectAt(ctx, run.RowKey, "0/adopt")
	if err != nil {
		return daemonproto.DispatchLifecycleReadResult{}, err
	}
	receipt, err := p.submission.publish(ctx, run, record)
	if err != nil {
		return daemonproto.DispatchLifecycleReadResult{}, err
	}
	expected := receipt.Result.Adoption.LifecycleReceipt
	for _, r := range read.Receipts {
		if r.Kind == "acceptance" && r.EffectID == expected.EffectID && r.Binding == expected.Binding &&
			r.CommandDigest == expected.CommandDigest && r.RequestDigest == expected.RequestDigest {
			return read, nil
		}
	}
	return daemonproto.DispatchLifecycleReadResult{}, poolstore.ErrConflict
}

func (s Submission) SubmitGuarded(ctx context.Context, params host.EnqueueParams) (host.EnqueueResult, error) {
	_, req, err := dispatch.GuardedSubmissionRequest(params)
	if err != nil {
		return host.EnqueueResult{}, err
	}
	spec, err := dispatch.LocalQueueSpecFromRequest(req)
	if err != nil {
		return host.EnqueueResult{}, err
	}
	if s.Executors != nil {
		params.AvailableExecutors = append([]string{}, s.Executors()...)
	}
	engine, err := dispatch.ResolveLocalEngine(spec.RequiredEngine, params.AvailableExecutors)
	if err != nil {
		return host.EnqueueResult{}, err
	}
	b := params.LifecycleBinding
	payload, err := json.Marshal(LeaseRequest{TaskSpec: spec.TaskSpec, Contract: spec.Contract, Workflow: spec.Workflow,
		OccurrenceKey: b.AdmissionKey, SessionID: b.SessionID})
	if err != nil {
		return host.EnqueueResult{}, err
	}
	c := s.Coordination
	run, err := c.Store.BeginAdmission(ctx, poolstore.EnqueueRequest{RunID: spec.Run.RunID, AdmissionKey: b.ProviderAdmissionKey,
		AdmissionDigest: params.RequestDigest, DispatchedAt: spec.Run.DispatchedAt, Target: s.Target, RequiredEngine: engine,
		PredecessorRunID: spec.Run.PredecessorRunID, TaskRef: spec.TaskID, Request: payload})
	if err != nil {
		return host.EnqueueResult{}, err
	}
	record, err := c.Store.EffectAt(ctx, run.RowKey, "0/adopt")
	if err != nil {
		return host.EnqueueResult{}, err
	}
	if record.Result.State == poolstore.OperationAbsent {
		view, err := c.contract(ctx, run.TaskRef)
		if err != nil {
			return host.EnqueueResult{}, err
		}
		cmd := coord.PoolCommand{Ref: c.ref(run, b.AdmissionKey, nil, coord.KindAdopt, "adopt"), Adopt: &params}
		cmd.Ref.TaskRevision = view.Revision
		until, ok := ctx.Deadline()
		if !ok {
			until = time.Now().Add(time.Minute)
		}
		op, err := operationRequest(cmd, nil, timefmt.Format(until))
		if err != nil {
			return host.EnqueueResult{}, err
		}
		record, err = c.Store.BeginOperation(ctx, op)
		if errors.Is(err, poolstore.ErrConflict) {
			record, err = c.Store.EffectAt(ctx, run.RowKey, "0/adopt")
		}
		if err != nil {
			return host.EnqueueResult{}, err
		}
	}
	receipt, err := s.publish(ctx, run, record)
	if err != nil {
		return host.EnqueueResult{}, err
	}
	return *receipt.Result.Adoption, nil
}

func (s Submission) publish(ctx context.Context, run poolstore.Run, record poolstore.OperationRecord) (coord.PoolReceipt, error) {
	c := s.Coordination
	receipt, err := c.deliver(ctx, record)
	if err != nil {
		return receipt, err
	}
	if receipt.Disposition == coord.Applied {
		command, err := commandFrom(record)
		if err != nil {
			return receipt, err
		}
		raw, err := json.Marshal(receipt.Result.Adoption)
		if err != nil {
			return receipt, err
		}
		if _, err := host.DecodeGuardedEnqueueResult(raw, *command.Adopt); err != nil {
			return receipt, err
		}
	}
	outcome, err := providerResult(receipt)
	if err != nil {
		return receipt, err
	}
	if _, err := c.Store.SettleOperation(ctx, record.Request, outcome); err != nil {
		return receipt, err
	}
	if refusal := poolRefusal(receipt); refusal != nil {
		_, err := c.Store.CancelPending(ctx, poolstore.PendingCancellation{AdmissionRef: run.AdmissionRef(), OperationKey: receipt.Ref.OperationID})
		if err != nil {
			return receipt, err
		}
		return receipt, &dispatch.SubmissionError{Disposition: dispatch.SubmissionRejected, Cause: refusal}
	}
	_, err = c.Store.PublishAdmission(ctx, run.AdmissionRef())
	return receipt, err
}
