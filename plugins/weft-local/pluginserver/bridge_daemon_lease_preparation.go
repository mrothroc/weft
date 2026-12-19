package pluginserver

import (
	"context"
	"encoding/json"
	"errors"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/daemonproto"
	hostproto "wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/queuepayload"
	"wefthq.dev/weft/plugins/weft-local/internal/service"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
)

func (b *daemonWorkerBackend) leaseStepError(phase string, err error) error {
	if err == nil && b.leasePreparationProbe != nil {
		return b.leasePreparationProbe(phase)
	}
	return err
}

func acquisitionFailure(phase string, err error, unknown bool) error {
	category := sqlite.RenewalStoreCategory(err)
	if category == "" {
		category = "storage_error"
		switch phase {
		case "decode":
			category = "invalid_lease"
		case "bind":
			category = "binding_error"
		case "encode":
			category = "encoding_error"
		}
	}
	wire := daemonproto.LeaseAcquisitionFailure(phase, category, unknown)
	return daemonproto.DecodeLeaseAcquisitionError(retainWorkerProtocolCause(wire, err))
}

// A canceled probe cannot turn a previously uncertain commit into a refusal.
// It returns no grant and never attempts another acquisition.
func (b *daemonWorkerBackend) canceledPendingLease(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		b.leaseAdmission.Lock()
		defer b.leaseAdmission.Unlock()
		if b.uncertainLease != nil {
			return acquisitionFailure("resolve", err, true)
		}
	}
	return nil
}

type preparedWorkerLease struct {
	fixed   *workerBinding
	record  *sqlite.QueueLeaseRecord
	capture workerExecution
	result  json.RawMessage
}

func (b *daemonWorkerBackend) leasePrepared(ctx context.Context, fixed *workerBinding, version int) (json.RawMessage, error) {
	b.leaseAdmission.Lock()
	defer b.leaseAdmission.Unlock()
	if b.scoped {
		return nil, acquisitionFailure("acquire", errors.New("acquisition cannot nest in mutation"), false)
	}
	if b.uncertainLease != nil {
		if version < hostproto.WorkerBindingContractVersion(b.uncertainLease.record.Run) {
			return nil, errors.New("pending worker grant requires its recorded run contract")
		}
		result, resolved, err := b.resolvePrepared(ctx, fixed)
		if resolved || err != nil {
			return result, err
		}
	}

	phase := "acquire"
	var result json.RawMessage
	var capture workerExecution
	rec, err := fixed.leaser.LeaseTaskPreparedVersion(ctx, b.store, version, func(ctx context.Context, scoped storage.Store, rec *sqlite.QueueLeaseRecord) error {
		phase = "decode"
		lease, err := queuepayload.DecodeQueueLease(rec)
		if err = b.leaseStepError(phase, err); err != nil {
			return err
		}
		if lease.Workflow.HasStageOverrides() && !fixed.stageOverrides {
			return &executor.ExecutionPlacementError{Reason: executor.ExecutionContractUnsupported, Placement: "pool", Capability: "stage_overrides_v1"}
		}
		phase = "task_read"
		_, err = fixed.taskSvc.InTransaction(scoped).Get(ctx, lease.TaskID)
		if errors.Is(err, model.ErrNotFound) {
			err = nil
		}
		if err = b.leaseStepError(phase, err); err != nil {
			return err
		}
		phase = "bind"
		capture, err = b.prepareExecutionForOwner(ctx, scoped, lease, rec.RowID, rec.LeaseGeneration, fixed.workerID, fixed.acquisitionRoot)
		if err != nil {
			return err
		}
		phase = "encode"
		if lease.Run.PredecessorRunID != "" {
			_, start, decision, e := service.PoolContinuation(ctx, scoped, lease.Run, lease.TaskID, fixed.root)
			if e != nil {
				return e
			}
			if start != nil {
				if !fixed.continuation {
					return executor.ErrContinuityHandoffUnavailable
				}
				lease.ParkedStart = start
				lease.ResumeDecisions = []executor.ResumeDecision{*decision}
			}
		}
		out := daemonproto.WorkerLeaseResultFromTaskLease(lease)
		if fixed.continuation && lease.Run.PredecessorRunID != "" && out.ParkedStart == nil {
			out.ParkedStart = &daemonproto.WorkerParkedStart{Version: 1, Kind: "ordinary"}
		}
		if err = out.ValidateContinuation(fixed.continuation); err != nil {
			return err
		}
		daemonproto.CaptureWorkerLeaseSelection(&out, rec.ProcessDrainVersion, rec.ProcessHost)
		result, err = marshalWorkerResult(out)
		if err != nil {
			return err
		}
		if _, err = daemonproto.DecodeWorkerLease(result); err != nil {
			return err
		}
		b.mu.Lock()
		sameRegistration := b.binding == fixed && b.registered
		b.mu.Unlock()
		if !sameRegistration {
			return errors.New("acquisition registration changed during preparation")
		}
		return b.leaseStepError(phase, nil)
	}, func(recoveryCtx context.Context, tx storage.Store, task, owner string) error {
		_, err := fixed.taskSvc.InTransaction(tx).ReleaseAudited(recoveryCtx, task, owner, "expired scheduler worker grant recovered")
		return err
	})
	if err != nil {
		if refusal := processWorkspaceProtocolRefusal(err); refusal != nil {
			return nil, refusal
		}
		var unknown *sqlite.LeaseCommitUnknownError
		if errors.As(err, &unknown) {
			b.uncertainLease = &preparedWorkerLease{fixed, rec, capture, result}
			return nil, acquisitionFailure("commit", err, true)
		}
		if errors.Is(err, sqlite.ErrQueueEmpty) {
			return nil, workerProtocolError(hostproto.CodeNoTasks, "no tasks available")
		}
		var identity *sqlite.RunIdentityRequiredError
		if errors.As(err, &identity) {
			refusal := daemonproto.ErrorWithKind(daemonproto.CodeInvalidParams, identity.Error(), identity.Reason())
			refusal.Details["task_id"] = identity.TaskID
			refusal.Details["lease_id"] = identity.LeaseID
			return nil, refusal
		}
		return nil, acquisitionFailure(phase, err, false)
	}
	b.publishExecution(capture)
	return result, nil
}

// Only a resolved exact-grant check clears the latch. Re-registration alone
// does not. A live committed result is delivered once without allocating again;
// a grant authoritatively absent, expired or superseded permits a fresh
// acquisition. A local timeout alone never resolves a provider outcome.
func (b *daemonWorkerBackend) resolvePrepared(ctx context.Context, fixed *workerBinding) (json.RawMessage, bool, error) {
	pending := b.uncertainLease
	reason, err := pending.fixed.leaser.ResolveUnpublishedPreparedLease(ctx, pending.record)
	if err != nil {
		return nil, false, acquisitionFailure("resolve", err, true)
	}
	switch reason {
	case "":
		if pending.fixed != fixed {
			return nil, false, acquisitionFailure("resolve", errors.New("pending grant belongs to previous registration"), true)
		}
		b.publishExecution(pending.capture)
		b.uncertainLease = nil
		return pending.result, true, nil
	case executor.LeaseLossNotFound, executor.LeaseLossExpired, executor.LeaseLossOwnerMismatch, executor.LeaseLossRenewalRefused:
		b.uncertainLease = nil
		return nil, false, nil
	default:
		return nil, false, acquisitionFailure("resolve", errors.New("pending grant requires queue recovery"), true)
	}
}

func processWorkspaceProtocolRefusal(err error) error {
	var refusal *storage.ProcessWorkspaceRefusal
	if !errors.As(err, &refusal) {
		return nil
	}
	return daemonproto.ErrorWithKind("CONFLICT", "persistent workspace is retained by an unproven process hold", daemonproto.ErrorKindProcessWorkspaceReuseUnproven)
}
