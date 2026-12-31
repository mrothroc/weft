package poolbackend

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/daemonproto"
	coord "wefthq.dev/weft/core/plugin/poolcoordproto"
	"wefthq.dev/weft/internal/daemon/poolstore"
)

type TaskCoordinator interface {
	Apply(context.Context, coord.PoolCommand) (coord.PoolReceipt, error)
	Inspect(context.Context, coord.PoolOperationRef) (coord.PoolReceipt, error)
	Cancel(context.Context, coord.PoolOperationRef) (coord.PoolReceipt, error)
}

// Coordination uses an invoke bound to the selected provider session. The
// signing key is configured out of band and never sent to the provider.
type Coordination struct {
	GateAudit daemonproto.GateAuditProfile // bound to the same provider session as Invoke
	Store     *poolstore.Store
	Scope     coord.PoolScope
	KeyID     string
	Key       ed25519.PrivateKey
	Invoke    func(context.Context, string, json.RawMessage) (json.RawMessage, error)
}

func (c *Coordination) contract(ctx context.Context, task string) (*coord.PoolTaskView, error) {
	req := coord.PoolContractRequest{Version: coord.Version, ProjectRoot: c.Scope.ProjectRoot, TaskRef: task}
	param, err := json.Marshal(req)
	if err != nil {
		return nil, err
	}
	raw, err := c.Invoke(ctx, coord.MethodPoolTaskContract, param)
	if err != nil {
		return nil, err
	}
	result, err := coord.DecodeContractResult(raw, req)
	if err != nil {
		return nil, err
	}
	if result.Scope != c.Scope {
		return nil, poolstore.ErrConflict
	}
	return result.Task, nil
}

func (c *Coordination) Apply(ctx context.Context, cmd coord.PoolCommand) (coord.PoolReceipt, error) {
	return c.invokeEffect(ctx, coord.MethodPoolTaskApply, cmd.Ref, &cmd)
}
func (c *Coordination) Inspect(ctx context.Context, ref coord.PoolOperationRef) (coord.PoolReceipt, error) {
	return c.invokeEffect(ctx, coord.MethodPoolTaskInspect, ref, nil)
}
func (c *Coordination) Cancel(ctx context.Context, ref coord.PoolOperationRef) (coord.PoolReceipt, error) {
	return c.invokeEffect(ctx, coord.MethodPoolTaskCancel, ref, nil)
}

func (c *Coordination) invokeEffect(ctx context.Context, method string, ref coord.PoolOperationRef, command *coord.PoolCommand) (coord.PoolReceipt, error) {
	var out coord.PoolReceipt
	id, epoch, err := c.Store.Authority(ctx)
	if err != nil {
		return out, err
	}
	if ref.Scope != c.Scope || id != ref.Scope.AuthorityID || epoch != ref.Scope.AuthorityEpoch {
		return out, poolstore.ErrConflict
	}
	record, err := c.Store.EffectAt(ctx, ref.RowKey, operationKey(ref.Grant, ref.Slot))
	if err != nil {
		return out, err
	}
	if record.Result.State == poolstore.OperationAbsent {
		return out, poolstore.ErrNotFound
	}
	saved, err := commandFrom(record)
	if err != nil {
		return out, err
	}
	savedRef, _ := json.Marshal(saved.Ref)
	requestRef, _ := json.Marshal(ref)
	if string(savedRef) != string(requestRef) {
		return out, poolstore.ErrConflict
	}
	if command != nil {
		digest, err := coord.CommandDigest(*command)
		if err != nil || digest != saved.Ref.Digest {
			return out, poolstore.ErrConflict
		}
	}
	witness, err := coord.Sign(c.Key, c.KeyID, method, saved.Ref, record.Digest, record.Request.AdmitUntil)
	if err != nil {
		return out, err
	}
	var request any = coord.PoolLookupRequest{Ref: ref, Witness: witness}
	if command != nil {
		request = coord.PoolApplyRequest{Command: saved, Witness: witness}
	}
	param, err := json.Marshal(request)
	if err != nil {
		return out, err
	}
	raw, err := c.Invoke(ctx, method, param)
	if err != nil {
		return out, err
	}
	return coord.DecodeReceipt(raw, ref, method)
}

func commandFrom(record poolstore.OperationRecord) (cmd coord.PoolCommand, err error) {
	if err = json.Unmarshal(record.Request.Payload, &cmd); err != nil {
		return cmd, err
	}
	digest, err := coord.CommandDigest(cmd)
	if err != nil || digest != cmd.Ref.Digest {
		return cmd, poolstore.ErrConflict
	}
	return cmd, nil
}

func operationKey(grant *coord.PoolGrantRef, slot string) string {
	var generation int64
	if grant != nil {
		generation = grant.Generation
	}
	return strconv.FormatInt(generation, 10) + "/" + slot
}

func grantRef(offer poolstore.Offer) *coord.PoolGrantRef {
	hash := sha256.Sum256([]byte(offer.Grant.LeaseToken))
	return &coord.PoolGrantRef{Attempt: offer.Grant.Attempt, Generation: offer.Grant.Generation,
		ExecutionID: offer.ExecutionID, WorkerID: offer.Grant.WorkerID, SessionInstance: offer.Grant.SessionInstance,
		GrantFingerprint: hex.EncodeToString(hash[:])}
}

func (c *Coordination) ref(run poolstore.Run, occurrence string, grant *coord.PoolGrantRef, kind coord.PoolKind, slot string) coord.PoolOperationRef {
	return coord.PoolOperationRef{Version: coord.Version, Scope: c.Scope, TaskRef: run.TaskRef,
		OccurrenceKey: occurrence, ProviderAdmissionKey: run.AdmissionKey, RowKey: run.RowKey,
		Run:   executor.RunAdmission{RunID: run.RunID, DispatchedAt: run.DispatchedAt, Placement: run.Placement, PredecessorRunID: run.PredecessorRunID},
		Grant: grant, OperationID: rand.Text(), Slot: slot, Kind: kind}
}

func (c *Coordination) beginExecution(ctx context.Context, execution poolstore.ExecutionRef, kind coord.PoolKind, slot string, build func(*coord.PoolCommand, *coord.PoolTaskView) error) (poolstore.OperationRecord, error) {
	offer, err := c.Store.ResolveExecution(ctx, execution)
	if err != nil {
		return poolstore.OperationRecord{}, err
	}
	grant := grantRef(offer)
	key := operationKey(grant, slot)
	prior, err := c.Store.EffectAt(ctx, offer.Run.RowKey, key)
	if err != nil {
		return prior, err
	}
	if prior.Result.State != poolstore.OperationAbsent {
		saved, err := commandFrom(prior)
		if err == nil && (saved.Ref.Kind != kind || saved.Ref.Scope != c.Scope || *saved.Ref.Grant != *grant) {
			err = poolstore.ErrConflict
		}
		return prior, err
	}
	view, err := c.contract(ctx, offer.Run.TaskRef)
	if err != nil {
		return prior, err
	}
	lease, err := readLeaseRequest(offer.Run.Request)
	if err != nil {
		return prior, err
	}
	cmd := coord.PoolCommand{Ref: c.ref(offer.Run, lease.OccurrenceKey, grant, kind, slot)}
	cmd.Ref.TaskRevision = view.Revision
	if err := build(&cmd, view); err != nil {
		return prior, err
	}
	var predecessor int64
	if cmd.Lock != nil && cmd.Lock.Predecessor != nil {
		old := cmd.Lock.Predecessor
		if old.RowKey != offer.Run.RowKey || old.RunID != offer.Run.RunID {
			return prior, poolstore.ErrConflict
		}
		actual, err := c.Store.EffectAt(ctx, old.RowKey, operationKey(&old.Grant, "lock"))
		if err != nil {
			return prior, err
		}
		if actual.Result.State != poolstore.OperationApplied {
			return prior, poolstore.ErrConflict
		}
		receipt, err := jsonReceipt(actual)
		if err != nil || receipt.Result == nil || receipt.Result.Lock == nil || *receipt.Result.Lock != *old {
			return prior, poolstore.ErrConflict
		}
		predecessor = old.Grant.Generation
	}
	current, err := c.Store.GetGrant(ctx, offer.Run.RunID, grant.Generation)
	if err != nil {
		return prior, err
	}
	req, err := operationRequest(cmd, &execution, current.ExpiresAt)
	if err != nil {
		return prior, err
	}
	record, err := c.Store.BeginExecutionEffect(ctx, req, predecessor, kind != coord.KindLock && kind != coord.KindAck)
	if errors.Is(err, poolstore.ErrConflict) {
		// A concurrent caller may have frozen this exact slot.
		existing, readErr := c.Store.EffectAt(ctx, offer.Run.RowKey, key)
		if readErr == nil && existing.Result.State != poolstore.OperationAbsent {
			saved, savedErr := commandFrom(existing)
			if savedErr == nil && saved.Ref.Kind == kind && *saved.Ref.Grant == *grant {
				return existing, nil
			}
		}
	}
	return record, err
}

func operationRequest(cmd coord.PoolCommand, execution *poolstore.ExecutionRef, until string) (poolstore.OperationRequest, error) {
	digest, err := coord.CommandDigest(cmd)
	if err != nil {
		return poolstore.OperationRequest{}, err
	}
	cmd.Ref.Digest = digest
	raw, err := json.Marshal(cmd)
	kind := string(cmd.Ref.Kind)
	if cmd.Ref.Slot == "terminal" {
		kind = cmd.Ref.Slot
	}
	return poolstore.OperationRequest{RowKey: cmd.Ref.RowKey, Kind: kind,
		Key: operationKey(cmd.Ref.Grant, cmd.Ref.Slot), Execution: execution, Payload: raw, AdmitUntil: until}, err
}

func jsonReceipt(record poolstore.OperationRecord) (coord.PoolReceipt, error) {
	saved, err := commandFrom(record)
	if err != nil {
		return coord.PoolReceipt{}, err
	}
	return coord.DecodeReceipt(record.Result.Payload, saved.Ref, coord.MethodPoolTaskApply)
}

func providerResult(receipt coord.PoolReceipt) (poolstore.OperationResult, error) {
	raw, err := json.Marshal(receipt)
	return poolstore.OperationResult{State: poolstore.OperationState(receipt.Disposition), Payload: raw}, err
}

func poolRefusal(receipt coord.PoolReceipt) error {
	if receipt.Disposition == coord.Applied {
		return nil
	}
	if receipt.Refusal != nil {
		return fmt.Errorf("%w: pool task effect %s", poolstore.ErrConflict, receipt.Refusal.Code)
	}
	return fmt.Errorf("%w: pool task effect %s", poolstore.ErrConflict, receipt.Disposition)
}

func (c *Coordination) deliver(ctx context.Context, record poolstore.OperationRecord) (coord.PoolReceipt, error) {
	if record.Result.State != poolstore.OperationPending {
		return jsonReceipt(record)
	}
	command, err := commandFrom(record)
	if err != nil {
		return coord.PoolReceipt{}, err
	}
	return c.Apply(ctx, command)
}

func (c *Coordination) lock(ctx context.Context, ref poolstore.ExecutionRef) error {
	record, err := c.beginExecution(ctx, ref, coord.KindLock, "lock", func(cmd *coord.PoolCommand, view *coord.PoolTaskView) error {
		cmd.Lock = &coord.LockCommand{Predecessor: view.Lock}
		return nil
	})
	if err != nil {
		return err
	}
	receipt, err := c.deliver(ctx, record)
	cancelled := ctx.Err()
	if cancelled != nil {
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		cmd, decodeErr := commandFrom(record)
		if decodeErr != nil {
			return decodeErr
		}
		if err != nil {
			receipt, err = c.Cancel(cleanup, cmd.Ref)
		}
		ctx = cleanup
	}
	if err != nil {
		return errors.Join(cancelled, err)
	}
	if cancelled != nil && receipt.Disposition == coord.Applied {
		if err := c.stageCompensation(ctx, record, receipt); err != nil {
			return errors.Join(cancelled, err)
		}
		return errors.Join(cancelled, c.release(ctx, ref))
	}
	return errors.Join(cancelled, poolRefusal(receipt), c.settleLock(ctx, record, receipt))
}

// settleLock records a lock receipt. A lock the provider did not apply
// withdraws its provisional grant with the same resolution.
func (c *Coordination) settleLock(ctx context.Context, record poolstore.OperationRecord, receipt coord.PoolReceipt) error {
	result, err := providerResult(receipt)
	if err != nil {
		return err
	}
	if record.Request.Execution == nil {
		return poolstore.ErrInvalid
	}
	if receipt.Disposition != coord.Applied {
		return c.Store.Abort(ctx, poolstore.AbortRequest{ExecutionRef: *record.Request.Execution,
			OperationKey: receipt.Ref.OperationID, Operation: &record.Request, Resolution: result})
	}
	_, err = c.Store.SettleOperation(ctx, record.Request, result)
	return err
}

func (c *Coordination) ack(ctx context.Context, ref poolstore.ExecutionRef) error {
	record, err := c.beginExecution(ctx, ref, coord.KindAck, "ack", func(cmd *coord.PoolCommand, view *coord.PoolTaskView) error {
		lock, err := currentLock(cmd.Ref, view)
		if err != nil {
			return err
		}
		cmd.Ack = &coord.AckCommand{Lock: lock}
		return nil
	})
	if err != nil {
		return err
	}
	receipt, err := c.deliver(ctx, record)
	if err != nil {
		return err
	}
	return errors.Join(c.settleAck(ctx, record, receipt), poolRefusal(receipt))
}

func (c *Coordination) settleAck(ctx context.Context, record poolstore.OperationRecord, receipt coord.PoolReceipt) error {
	result, err := providerResult(receipt)
	if err != nil {
		return err
	}
	_, err = c.Store.SettleExecutionEffect(ctx, record.Request, result, true, nil, nil)
	return err
}

func currentLock(ref coord.PoolOperationRef, view *coord.PoolTaskView) (coord.ReceiptRef, error) {
	if view.Lock == nil || view.Lock.RowKey != ref.RowKey || view.Lock.RunID != ref.Run.RunID || view.Lock.Grant != *ref.Grant {
		return coord.ReceiptRef{}, poolstore.ErrStaleGrant
	}
	return view.Lock.Receipt, nil
}

func (c *Coordination) progress(ctx context.Context, ref poolstore.ExecutionRef, progress coord.ProgressCommand) error {
	if progress.Gate != nil {
		projected, err := c.GateAudit.Project(*progress.Gate)
		if err != nil {
			return err
		}
		progress.Gate = &projected
	}
	record, err := c.beginExecution(ctx, ref, coord.KindProgress, "progress/"+rand.Text(), func(cmd *coord.PoolCommand, view *coord.PoolTaskView) error {
		lock, err := currentLock(cmd.Ref, view)
		progress.Lock = lock
		cmd.Progress = &progress
		return err
	})
	if err != nil {
		return err
	}
	receipt, err := c.deliver(ctx, record)
	if err != nil {
		return err
	}
	return errors.Join(c.settleOperation(ctx, record, receipt), poolRefusal(receipt))
}

func (c *Coordination) settleOperation(ctx context.Context, record poolstore.OperationRecord, receipt coord.PoolReceipt) error {
	result, err := providerResult(receipt)
	if err != nil {
		return err
	}
	_, err = c.Store.SettleOperation(ctx, record.Request, result)
	return err
}

func (c *Coordination) terminal(ctx context.Context, req poolstore.TerminalRequest, payload any) error {
	var kind coord.PoolKind
	switch req.Kind {
	case poolstore.TerminalComplete:
		kind = coord.KindComplete
	case poolstore.TerminalFail:
		kind = coord.KindFail
	case poolstore.TerminalEscalate:
		kind = coord.KindEscalate
	default:
		// Scheduler cancellation settles in core; it is never a plugin task effect.
		return fmt.Errorf("%w: terminal kind %q has no coordinated task effect", poolstore.ErrInvalid, req.Kind)
	}
	record, err := c.beginExecution(ctx, req.ExecutionRef, kind, "terminal", func(cmd *coord.PoolCommand, view *coord.PoolTaskView) error {
		lock, err := currentLock(cmd.Ref, view)
		setTerminalArm(cmd, req, payload, lock)
		return err
	})
	if err != nil {
		return err
	}
	cmd, err := commandFrom(record)
	if err != nil {
		return err
	}
	_, lock, err := terminalRequest(record, cmd)
	if err != nil {
		return err
	}
	retry := coord.PoolCommand{Ref: cmd.Ref}
	setTerminalArm(&retry, req, payload, lock)
	if digest, err := coord.CommandDigest(retry); err != nil || digest != cmd.Ref.Digest {
		return poolstore.ErrConflict
	}
	receipt, err := c.deliver(ctx, record)
	if err != nil {
		return err
	}
	return errors.Join(c.settleTerminal(ctx, record, receipt, req, lock), poolRefusal(receipt))
}

// setTerminalArm freezes a runner terminal into its command arm. terminalRequest
// is its inverse, so recovery rebuilds exactly the request the runner reported.
func setTerminalArm(cmd *coord.PoolCommand, req poolstore.TerminalRequest, payload any, lock coord.ReceiptRef) {
	switch value := payload.(type) {
	case executor.RunResult:
		cmd.Complete = &coord.CompleteCommand{Lock: lock, Result: value, Drain: *req.Drain}
	case string:
		cmd.Fail = &coord.FailCommand{Lock: lock, Reason: value, Drain: *req.Drain}
	case executor.EscalationEvent:
		cmd.Escalate = &coord.EscalateCommand{Lock: lock, Event: value, Drain: *req.Drain}
	}
}

// settleTerminal records a terminal receipt in core, staging the release it
// commits, and then delivers that release unless capacity is held.
func (c *Coordination) settleTerminal(ctx context.Context, record poolstore.OperationRecord, receipt coord.PoolReceipt, req poolstore.TerminalRequest, lock coord.ReceiptRef) error {
	outcome, err := providerResult(receipt)
	if err != nil {
		return err
	}
	var release *poolstore.OperationRequest
	if receipt.Disposition == coord.Applied {
		if receipt.Ref.Kind == coord.KindEscalate {
			req.EscalationID, err = c.Store.EscalationForPause(ctx, receipt.Ref.TaskRef, receipt.Result.Terminal.PauseID)
			if err != nil {
				return err
			}
		}
		stage, err := releaseRequest(record.Request, receipt, lock, coord.ReleaseTerminal)
		if err != nil {
			return err
		}
		release = &stage
	}
	end, err := c.Store.SettleExecutionEffect(ctx, record.Request, outcome, false, &req, release)
	if err != nil || receipt.Disposition != coord.Applied {
		return err
	}
	if end.CapacityHeld {
		return nil
	}
	return c.release(ctx, req.ExecutionRef)
}

func releaseRequest(source poolstore.OperationRequest, basis coord.PoolReceipt, lock coord.ReceiptRef, mode coord.ReleaseMode) (poolstore.OperationRequest, error) {
	ref := basis.Ref
	ref.Kind, ref.Slot, ref.TaskRevision = coord.KindRelease, "release", basis.ResultRevision
	ref.OperationID += "/release"
	// A release has exact committed authority and can be replayed after the
	// acquisition expires. The provider still compares the complete lock tuple.
	return operationRequest(coord.PoolCommand{Ref: ref, Release: &coord.ReleaseCommand{
		Lock: lock, Basis: basis.Ref.Receipt(), Mode: mode,
	}}, source.Execution, "9999-12-31T23:59:59.000000000Z")
}

func (c *Coordination) release(ctx context.Context, ref poolstore.ExecutionRef) error {
	offer, err := c.Store.ResolveExecution(ctx, ref)
	if err != nil {
		return err
	}
	grant := grantRef(offer)
	record, err := c.Store.EffectAt(ctx, offer.Run.RowKey, operationKey(grant, "release"))
	if err != nil {
		return err
	}
	if record.Result.State == poolstore.OperationAbsent {
		lock, err := c.Store.EffectAt(ctx, offer.Run.RowKey, operationKey(grant, "lock"))
		if err != nil {
			return err
		}
		basis, err := jsonReceipt(lock)
		if err != nil || basis.Disposition != coord.Applied {
			return poolstore.ErrStaleGrant
		}
		if err := c.stageCompensation(ctx, lock, basis); err != nil {
			return err
		}
		record, err = c.Store.EffectAt(ctx, offer.Run.RowKey, operationKey(grant, "release"))
		if err != nil {
			return err
		}
	}
	receipt, err := c.deliver(ctx, record)
	if err != nil {
		return err
	}
	return c.settleRelease(ctx, record, receipt)
}

// settleRelease records an applied release. A refused release stays pending:
// its authority is already committed in core, so only an applied receipt ends it.
func (c *Coordination) settleRelease(ctx context.Context, record poolstore.OperationRecord, receipt coord.PoolReceipt) error {
	if err := poolRefusal(receipt); err != nil {
		return err
	}
	result, err := providerResult(receipt)
	if err != nil {
		return err
	}
	if receipt.Result.Release.Mode == coord.ReleasePreEntry {
		return c.Store.SettlePreEntryRelease(ctx, record.Request, result)
	}
	_, err = c.Store.SettleOperation(ctx, record.Request, result)
	return err
}

func (c *Coordination) stageCompensation(ctx context.Context, lock poolstore.OperationRecord, basis coord.PoolReceipt) error {
	request, err := releaseRequest(lock.Request, basis, basis.Ref.Receipt(), coord.ReleasePreEntry)
	if err != nil {
		return err
	}
	outcome, err := providerResult(basis)
	if err != nil {
		return err
	}
	return c.Store.StagePreEntryRelease(ctx, lock.Request, outcome, request)
}
