package pluginserver

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"time"
	"wefthq.dev/weft/core/executor"
	coreproto "wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/transport"
	"wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/internal/daemon/escalation"
	"wefthq.dev/weft/internal/daemon/scheduler"
	"wefthq.dev/weft/internal/taskevents"
	weftlocal "wefthq.dev/weft/plugins/weft-local"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
)

type workerMutationKey struct{}
type committedPublisher struct {
	store     storage.Store
	publisher taskevents.Publisher
}

func (p committedPublisher) Publish(ctx context.Context, event taskevents.Event) error {
	if !sqlite.AfterCommit(p.store, func() {
		delivery, cancel := detachedRequest(ctx)
		defer cancel()
		_ = p.publisher.Publish(delivery, event)
	}) {
		return errors.New("notification requires guarded transaction")
	}
	return nil
}

// mutateExecution authenticates the operation receipt separately from active
// grant authority. The task services, audit, outbox and queue share one writer.
func (b *daemonWorkerBackend) mutateExecution(ctx context.Context, raw json.RawMessage, kind string, handler func(*daemonWorkerBackend, context.Context, json.RawMessage) (json.RawMessage, error)) (json.RawMessage, error) {
	// Preserve presence-sensitive fields in the immutable request across attempts.
	raw = append(json.RawMessage(nil), raw...)
	fixed := b.requestBinding(ctx)
	if kind == "escalate" {
		var cancel context.CancelFunc
		ctx, cancel = escalation.WithInboxBudget(ctx)
		defer cancel()
	}
	if kind == "complete" || kind == "fail" || kind == "escalate" {
		var cancel context.CancelFunc
		ctx, cancel = detachedTerminalContext(ctx)
		defer cancel()
	}
	var p struct {
		coreproto.WorkerExecutionBinding
		TaskID     string                        `json:"task_id"`
		LockerID   string                        `json:"locker_id"`
		LeaseToken string                        `json:"lease_token"`
		Record     executor.GateEvaluationRecord `json:"record"`
	}
	// Validate the complete operation before projecting its authority fields.
	var complete any
	var problem *executor.EnvironmentProblem
	switch kind {
	case "ack":
		complete = new(daemonproto.LeaseTokenParams)
	case "progress":
		complete = new(daemonproto.WorkerProgressParams)
	case "output":
		complete = new(daemonproto.WorkerOutputParams)
	case "gate":
		complete = new(daemonproto.WorkerGateEvaluationParams)
	case "workflow":
		complete = new(daemonproto.BoundWorkerWorkflowStateParams)
	case "run_state":
		complete = new(coreproto.WorkerRunStateParams)
	case "artifact":
		complete = new(daemonproto.WorkerArtifactParams)
	case "complete":
		complete = new(coreproto.WorkerCompleteParams)
	case "fail":
		decoded, err := coreproto.DecodeWorkerFailParams(raw)
		if err != nil {
			return nil, err
		}
		problem, err = sqlite.EnvironmentFailure(decoded.Reason, decoded.LeaseToken)
		if err != nil {
			return nil, err
		}
		if problem != nil && (decoded.Run == nil || decoded.Lease == nil || decoded.ExecutionID == "") {
			return nil, workerProtocolError("INVALID_PARAMS", "environment report requires a bound run")
		}
		complete = &decoded
	case "escalate":
		decoded, err := coreproto.DecodeWorkerEscalateParams(raw)
		if err != nil {
			return nil, err
		}
		complete = &decoded
	case "lock", "unlock":
		complete = new(daemonproto.LockParams)
	default:
		return nil, workerProtocolError("INVALID_PARAMS", "unknown worker mutation")
	}
	if err := decodeWorkerParams(raw, complete); err != nil {
		return nil, err
	}
	canonical, err := json.Marshal(complete)
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(canonical, &p); err != nil {
		return nil, err
	}

	if p.ExecutionID == "" && p.Lease == nil {
		b.mu.Lock()
		required := b.executionBindingsRequired
		b.mu.Unlock()
		if required && (kind == "lock" || kind == "unlock") {
			return nil, coreproto.LeaseLossError(executor.LeaseLoss{ExecutionID: p.ExecutionID, TaskID: p.TaskID, Lease: executor.LeaseRef{Token: p.LeaseToken}, Reason: executor.LeaseLossRenewalRefused})
		}
		return handler(b, context.WithValue(ctx, workerMutationKey{}, true), raw)
	}
	b.mu.Lock()
	gateBinding := b.executions[p.ExecutionID].binding
	b.mu.Unlock()
	gateBinding.ExecutionID = p.ExecutionID
	release, err := acquireExecutionMutation(ctx, b, gateBinding)
	if err != nil {
		return nil, err
	}
	defer release()
	b.mu.Lock()
	capture, known := b.executions[p.ExecutionID]
	owner, root, taskRoot, leaser := fixed.workerID, fixed.acquisitionRoot, fixed.root, fixed.leaser
	b.mu.Unlock()
	if !known && b.processDrainDeclared && p.Lease != nil && p.LeaseToken == p.Lease.Token && (kind == "fail" || kind == "escalate") {
		savedBinding := executor.LeaseBinding{TaskID: p.TaskID, ExecutionID: p.ExecutionID, Lease: *p.Lease}
		if p.Run != nil {
			savedBinding.Run = *p.Run
		}
		replayed := false
		replayErr := b.store.WithTx(ctx, func(store storage.Store) error {
			port, ok := store.(storage.ProcessHoldReportReplay)
			if !ok {
				return errors.New("process receipt requires native transaction")
			}
			var e error
			replayed, e = port.ReplayProcessHoldReport(ctx, savedBinding, processDrainDigest(canonical), owner, root)
			return e
		})
		if replayErr != nil {
			return nil, replayErr
		}
		if replayed {
			return nil, nil
		}
	}
	if !known || p.Lease == nil || capture.binding.Lease != *p.Lease || capture.workerID != owner || capture.root != root {
		return nil, coreproto.LeaseLossError(executor.LeaseLoss{ExecutionID: p.ExecutionID, TaskID: capture.binding.TaskID, Lease: capture.binding.Lease, Reason: executor.LeaseLossRenewalRefused})
	}
	if (p.TaskID != "" && p.TaskID != capture.binding.TaskID) || (p.Record.TaskID != "" && p.Record.TaskID != capture.binding.TaskID) || (p.LeaseToken != "" && p.LeaseToken != capture.binding.Lease.Token) {
		return nil, workerProtocolError("INVALID_PARAMS", "mutation task does not match captured lease")
	}
	if kind == "unlock" && capture.settled && capture.terminalKind != "" && !capture.lockHeld && p.LockerID == capture.workerID && p.TaskID == capture.binding.TaskID {
		return (&taskLockBackend{unlockReceipt: &executionUnlockReceipt{params: daemonproto.LockParams{WorkerExecutionBinding: p.WorkerExecutionBinding, TaskID: p.TaskID, LockerID: p.LockerID}, released: true}}).handleUnlock(ctx, raw)
	}
	if capture.lost != "" {
		return nil, coreproto.LeaseLossError(executor.LeaseLoss{ExecutionID: p.ExecutionID, TaskID: capture.binding.TaskID, Lease: capture.binding.Lease, Reason: executor.LeaseLossRenewalRefused})
	}
	terminal := capture.settled
	duplicate := false
	if terminal {
		duplicate = capture.terminalKind == kind && kind != ""
		cleanup := kind == "unlock" && capture.lockHeld
		// One lease token admits exactly one terminal report. A different
		// terminal kind is refused rather than treated as a legacy
		// Fail-then-Escalate continuation: core never sends the pair
		// (runner-contract R3/R4, KB 0fcfef68), so only an older worker
		// binary reaches here and it must get the typed refusal.
		if !duplicate && !cleanup {
			return nil, coreproto.LeaseLossError(executor.LeaseLoss{ExecutionID: p.ExecutionID, TaskID: capture.binding.TaskID, Lease: capture.binding.Lease, Reason: executor.LeaseLossRenewalRefused})
		}
	}
	b.mu.Lock()
	current := b.executions[p.ExecutionID]
	current.pendingMutations++
	b.executions[p.ExecutionID] = current
	b.mu.Unlock()
	defer func() {
		b.mu.Lock()
		if current, ok := b.executions[p.ExecutionID]; ok && current.binding.Equal(capture.binding) {
			if current.pendingMutations > 0 {
				current.pendingMutations--
			}
			b.executions[p.ExecutionID] = current
		}
		b.mu.Unlock()
	}()
	ctx = executor.WithLeaseBinding(ctx, capture.binding)
	var result json.RawMessage
	var scoped *daemonWorkerBackend
	var reportErr, deliveryErr error
	var campaign mutationCampaign
	var earlier error
	for {
		if campaign.active {
			if admissionErr := b.revalidateMutation(fixed, capture); admissionErr != nil {
				return nil, mutationFailure(kind, admissionErr, nil, earlier)
			}
			if !campaign.admit(ctx, time.Now()) {
				return nil, mutationFailure(kind, earlier, nil, ctx.Err())
			}
		}
		result, scoped, reportErr, deliveryErr = nil, nil, nil, nil
		attemptCtx, attempt := sqlite.WithMutationAttempt(ctx)
		err = leaser.WithLeaseMutation(attemptCtx, b.store, terminal, func(txctx context.Context, store storage.Store) error {
			if terminal && (kind == "fail" || kind == "escalate") {
				required, e := leaser.ProcessDrainRequired(txctx, store, capture.storageRef)
				if e != nil {
					return e
				}
				if kind == "fail" && !required && capture.terminalDigest != processDrainDigest(canonical) {
					recorded, err := sqlite.HasWorkerEnvironmentProblem(txctx, store, taskRoot, capture.binding)
					if err != nil {
						return err
					}
					required = recorded || problem != nil
				}
				if required && (!duplicate || capture.terminalDigest != processDrainDigest(canonical)) {
					return storage.ErrProcessHoldConflict
				}
			}
			admit := func() error {
				if err := b.revalidateMutation(fixed, capture); err != nil {
					return err
				}
				if !campaign.admit(txctx, time.Now()) {
					return errors.Join(earlier, txctx.Err())
				}
				return nil
			}
			if duplicate {
				return admit()
			}
			overlay := *fixed
			overlay.taskSvc = newRootTaskService(store, taskRoot, b.taskSvcOpts...).InTransaction(store)
			overlay.reporter = scheduler.NewLocalTaskSource(newTaskClaimAdapter(overlay.taskSvc, fixedOwner, owner, "worker released local queue task"), &workerUpdater{taskSvc: overlay.taskSvc, workerID: owner}, fixed.escalation)
			overlay.reporter.SetEventPublisher(committedPublisher{store, taskevents.NewSocketPublisher(taskRoot)})
			scoped = &daemonWorkerBackend{binding: &overlay, scoped: true, processDrainDeclared: b.processDrainDeclared, noEngineLaunchDeclared: b.noEngineLaunchDeclared, caps: b.caps, store: store, deliveryStore: b.store, deliveryError: &deliveryErr, registered: true, taskSvcOpts: b.taskSvcOpts, executions: map[string]workerExecution{p.ExecutionID: capture}, executionBindingsRequired: true}
			if err := admit(); err != nil {
				return err
			}
			attempt.EnterCallback()
			var err error
			result, err = handler(scoped, context.WithValue(context.WithValue(txctx, processHoldDigestKey{}, processDrainDigest(canonical)), workerMutationKey{}, true), raw)
			if admissionErr := b.revalidateMutation(fixed, capture); admissionErr != nil {
				return retainMutationCause(admissionErr, err)
			}
			var protocol *transport.ProtocolError
			if problem == nil && errors.As(err, &protocol) && protocol != nil && (protocol.Code == daemonproto.CodeReportRefused || protocol.Code == daemonproto.CodeReportUnavailable) {
				reportErr = err
				return nil
			}
			if err == nil && (kind == "ack" || kind == "lock") {
				return leaser.AcknowledgeGrant(txctx)
			}
			if err == nil && (kind == "complete" || kind == "fail" || kind == "escalate") {
				port, ok := store.(storage.SchedulerDispatchFeedbackStore)
				if !ok {
					return lifecycleBridgeUnavailable()
				}
				if feedbackErr := port.RecordSchedulerDispatchOutcome(txctx, capture.binding, kind); feedbackErr != nil {
					return feedbackErr
				}
			}
			return err
		})
		if err == nil {
			break
		}
		cause := mutationStoreCause(errors.Join(attempt.Cause(), reportErr))
		if !attempt.Replayable(ctx, mutationCallbackReplayable(kind, complete), cause) {
			return nil, mutationFailure(kind, err, reportErr, earlier)
		}
		delay, retry := campaign.next(ctx, time.Now())
		if !retry {
			return nil, mutationFailure(kind, err, reportErr, earlier)
		}
		earlier = errors.Join(earlier, err)
		if waitErr := waitMutationRetry(ctx, delay); waitErr != nil {
			return nil, mutationFailure(kind, err, reportErr, errors.Join(earlier, waitErr))
		}
	}
	if !duplicate {
		b.mu.Lock()
		if current, ok := b.executions[p.ExecutionID]; ok && current.binding.Equal(capture.binding) {
			next := scoped.executions[p.ExecutionID]
			next.pendingMutations = current.pendingMutations
			next.lost = current.lost
			next.settled = current.settled
			switch kind {
			case "complete", "fail", "escalate":
				next.terminalKind = kind
				next.terminalDigest = processDrainDigest(canonical)
			case "ack":
				next.acknowledged = true
			case "lock":
				next.lockHeld = true
			case "unlock":
				next.lockHeld = false
			}
			b.executions[p.ExecutionID] = next
			if kind == "complete" || kind == "fail" || kind == "escalate" {
				b.markExecutionSettledLocked(next.binding)
			}
		}
		b.mu.Unlock()
	}
	if deliveryErr != nil {
		if busy := weftlocal.InboxBusyProtocol(deliveryErr); busy != nil {
			return nil, busy
		}
		return nil, workerProtocolError("INTERNAL", deliveryErr.Error())
	}
	return result, reportErr
}

func workerEventPublisher(store storage.Store, root string) taskevents.Publisher {
	if sqlite.IsTransaction(store) {
		return committedPublisher{store, taskevents.NewSocketPublisher(root)}
	}
	return taskevents.NewSocketPublisher(root)
}

// The gate spans commit and capture publication, so another mutation cannot
// reuse an acquired-lock receipt after its SQL unlock has committed.
// executionMutationKey is the sole guarded identity map key; every construction
// must canonicalize binding so equivalent timestamps share the same gate.
type executionMutationKey struct {
	backend *daemonWorkerBackend
	binding executor.LeaseBinding
}
type executionMutationGate struct {
	token chan struct{}
	refs  int
}

var executionMutations = struct {
	sync.Mutex
	entries map[executionMutationKey]*executionMutationGate
}{entries: make(map[executionMutationKey]*executionMutationGate)}

func acquireExecutionMutation(ctx context.Context, b *daemonWorkerBackend, binding executor.LeaseBinding) (func(), error) {
	key := executionMutationKey{b, binding.Canonical()}
	executionMutations.Lock()
	gate := executionMutations.entries[key]
	if gate == nil {
		gate = &executionMutationGate{token: make(chan struct{}, 1)}
		gate.token <- struct{}{}
		executionMutations.entries[key] = gate
	}
	gate.refs++
	executionMutations.Unlock()
	drop := func() {
		executionMutations.Lock()
		gate.refs--
		if gate.refs == 0 {
			delete(executionMutations.entries, key)
		}
		executionMutations.Unlock()
	}
	select {
	case <-ctx.Done():
		drop()
		return nil, ctx.Err()
	case <-gate.token:
		return func() { gate.token <- struct{}{}; drop() }, nil
	}
}
