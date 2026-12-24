package pluginserver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/transport"
	coreworker "wefthq.dev/weft/core/worker"
	hostproto "wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/internal/daemon/scheduler"
	"wefthq.dev/weft/internal/taskevents"
	"wefthq.dev/weft/plugins/weft-local/internal/service"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
)

// workerBinding is immutable configuration. Its dependencies retain their own
// synchronized caches and storage lifetime; registration never repoints them.
type workerBinding struct {
	stageOverrides                  bool
	continuation                    bool
	workerID, acquisitionRoot, root string
	maxParallel                     int
	workspaceProfile                string
	workspaceKind                   string
	runtimeLocator                  string
	boundAdmissionContract          bool
	engines                         []string
	taskSvc                         *service.TaskService
	leaser                          *sqlite.SQLiteTaskLeaser
	reporter                        *scheduler.LocalTaskSource
	escalation                      *workerEscalationCreator
}

const (
	workerBindingAdmissionBudget      = 250 * time.Millisecond
	workerBindingHeldErrorKind        = "worker_binding_held"
	workerBindingBusyErrorKind        = daemonproto.ErrorKindWorkerBindingBusy
	workerBindingUnavailableErrorKind = "worker_binding_unavailable"
)

type workerBindingContextKey struct{ backend *daemonWorkerBackend }

func (b *daemonWorkerBackend) snapshotBinding() *workerBinding {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.binding
}

// beginWorkerRequest holds read admission through commit, delivery and receipt
// publication. Recursive callbacks reuse the capture; no reader queues a writer.
func (b *daemonWorkerBackend) beginWorkerRequest(ctx context.Context) (context.Context, func()) {
	if b.scoped || ctx.Value(workerBindingContextKey{b}) != nil {
		return ctx, func() {}
	}
	b.registrationGate.RLock()
	b.mu.Lock()
	fixed := b.binding
	b.advanceRequestRevisionLocked()
	b.requestsInFlight++
	b.mu.Unlock()
	ctx = context.WithValue(ctx, workerBindingContextKey{b}, fixed)
	return ctx, func() {
		b.mu.Lock()
		b.advanceRequestRevisionLocked()
		b.requestsInFlight--
		b.mu.Unlock()
		b.registrationGate.RUnlock()
	}
}

func (b *daemonWorkerBackend) advanceRequestRevisionLocked() {
	if b.requestRevision < math.MaxUint64 {
		b.requestRevision++
	}
}

func (b *daemonWorkerBackend) requestBinding(ctx context.Context) *workerBinding {
	if b.scoped {
		return b.binding
	}
	if fixed, ok := ctx.Value(workerBindingContextKey{b}).(*workerBinding); ok && fixed != nil {
		return fixed
	}
	// Private fixture helpers can be called without a handler admission.
	if fixed := b.snapshotBinding(); fixed != nil {
		return fixed
	}
	return &workerBinding{}
}

func (b *daemonWorkerBackend) constructBinding(id, acquisitionRoot string, engines []string, old *workerBinding) (*workerBinding, error) {
	if b.buildBinding != nil {
		return b.buildBinding(id, acquisitionRoot, engines, old)
	}
	return b.buildWorkerBinding(id, acquisitionRoot, engines, old)
}

func (b *daemonWorkerBackend) buildWorkerBinding(id, acquisitionRoot string, engines []string, old *workerBinding) (*workerBinding, error) {
	root := acquisitionRoot
	if root == "" && old != nil {
		root = old.root
	}
	leaser, err := b.caps.NewTaskLeaser(id, acquisitionRoot, engines)
	if err != nil {
		return nil, err
	}
	var svc *service.TaskService
	if old != nil && old.root == root {
		svc = old.taskSvc
	}
	if svc == nil {
		svc = newRootTaskService(b.store, root, b.taskSvcOpts...)
	}
	escalation := &workerEscalationCreator{root: root}
	reporter := scheduler.NewLocalTaskSource(newTaskClaimAdapter(svc, fixedOwner, id, "worker released local queue task"), &workerUpdater{taskSvc: svc, workerID: id}, escalation)
	reporter.SetEventPublisher(taskevents.NewSocketPublisher(root))
	return &workerBinding{workerID: id, acquisitionRoot: acquisitionRoot, engines: storage.NormalizeLeaseEngines(engines), root: root, taskSvc: svc, leaser: leaser, reporter: reporter, escalation: escalation}, nil
}

// bindOwner publishes a complete candidate. Only worker_register may call this
// in production; private fixtures deliberately bypass registration admission.
func (b *daemonWorkerBackend) bindOwner(id, root string, engines []string, prepared ...*workerBinding) error {
	engines = storage.NormalizeLeaseEngines(engines)
	old := b.snapshotBinding()
	if old != nil && old.workerID == id && old.acquisitionRoot == root && slices.Equal(old.engines, engines) && (len(prepared) == 0 || (prepared[0].stageOverrides == old.stageOverrides && prepared[0].continuation == old.continuation && prepared[0].maxParallel == old.maxParallel && prepared[0].workspaceProfile == old.workspaceProfile && prepared[0].workspaceKind == old.workspaceKind && prepared[0].runtimeLocator == old.runtimeLocator && prepared[0].boundAdmissionContract == old.boundAdmissionContract)) {
		return nil
	}
	var candidate *workerBinding
	var err error
	switch len(prepared) {
	case 0:
		candidate, err = b.constructBinding(id, root, engines, old)
	case 1:
		candidate = prepared[0]
	default:
		return errors.New("one prepared worker binding required")
	}
	if err != nil {
		return err
	}
	if candidate == nil || candidate.workerID != id || candidate.acquisitionRoot != root || !slices.Equal(candidate.engines, engines) || candidate.taskSvc == nil || candidate.leaser == nil || candidate.reporter == nil || candidate.escalation == nil {
		return errors.New("incomplete or mismatched worker binding")
	}
	b.mu.Lock()
	b.stopPeriodicWorktreePruneLocked()
	b.binding = candidate
	b.mu.Unlock()
	return nil
}

// isRegistered reports whether worker_register has bound a real (non-placeholder)
// worker identity to this backend. It is the signal that an attributed write can
// name a worker that actually exists.
func (b *daemonWorkerBackend) isRegistered() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.registered
}

// markRegistered records that worker_register has supplied this worker's real
// identity. It is set by handleRegister and deliberately NOT by the construction
// bind, which installs only the placeholder identity — the whole point of the
// flag is to distinguish those two binds.
func (b *daemonWorkerBackend) markRegistered() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.registered = true
}

func bindingAdmissionError(kind, message string) error {
	code := transport.ProtocolCodeConflict
	if kind == workerBindingUnavailableErrorKind {
		code = hostproto.CodeInternal
	}
	return daemonproto.ErrorWithKind(code, message, kind)
}

// workerBindingHeldRefusal returns only a concrete held-binding refusal; a
// typed-nil ProtocolError in the chain is not a refusal.
func workerBindingHeldRefusal(err error) *transport.ProtocolError {
	var refusal *transport.ProtocolError
	if errors.As(err, &refusal) && refusal != nil && refusal.Details[daemonproto.ErrorKindDetailKey] == workerBindingHeldErrorKind {
		return refusal
	}
	return nil
}

func (b *daemonWorkerBackend) handleRegister(ctx context.Context, params json.RawMessage) (json.RawMessage, error) {
	p, err := hostproto.DecodeWorkerRegisterParams(params)
	if err != nil {
		return nil, err
	}
	id, root := p.Identity.WorkerID, p.Identity.Labels[coreworker.ProjectRootLabel]
	maxParallel := p.Identity.MaxParallel
	if maxParallel == 0 {
		maxParallel = 1
	} // WorkerIdentity's existing default.
	profile := ""
	if b.processDrainDeclared {
		switch value := p.Identity.Labels[daemonproto.ProcessDrainWorkspaceLabel]; value {
		case daemonproto.ProcessDrainWorkspacePersistentRoot, daemonproto.ProcessDrainWorkspaceLeaseIsolated:
			profile = value
		}
	}
	engines := storage.NormalizeLeaseEngines(p.Identity.Engines)
	workspaceKind := p.Identity.Labels[daemonproto.ExternalEffectWorkspaceKindLabel]
	runtimeLocator := p.Identity.Labels[daemonproto.ExternalEffectRuntimeLocatorLabel]
	if (workspaceKind != daemonproto.ExternalEffectWorkspaceManaged && workspaceKind != daemonproto.ExternalEffectWorkspaceTmpdir) || !filepath.IsAbs(runtimeLocator) || filepath.Clean(runtimeLocator) != runtimeLocator {
		runtimeLocator = ""
	}
	overrides := p.Identity.Labels[daemonproto.StageOverrideLabel] == "v1"
	continuation := workspaceKind == daemonproto.ExternalEffectWorkspaceManaged && p.Identity.Labels[daemonproto.RunContinuationLabel] == "v1"
	boundAdmissionContract := p.Identity.Labels[daemonproto.WorkerAdmissionContractLabel] == daemonproto.WorkerAdmissionBoundLockAck
	old := b.snapshotBinding()
	if old != nil && old.workerID == id && old.acquisitionRoot == root && slices.Equal(old.engines, engines) && old.workspaceKind == workspaceKind && old.runtimeLocator == runtimeLocator && old.stageOverrides == overrides && old.continuation == continuation && old.boundAdmissionContract == boundAdmissionContract && (!b.processDrainDeclared || (old.maxParallel == maxParallel && old.workspaceProfile == profile)) {
		admitted, done := b.beginWorkerRequest(ctx)
		defer done()
		if b.requestBinding(admitted) != old {
			return nil, bindingAdmissionError(workerBindingBusyErrorKind, "registration changed; retry")
		}
		b.markRegistered()
		b.registrationAdvisory(admitted, old)
		return marshalWorkerResult(coreworker.RegisterResponse{WorkerID: id, HeartbeatInterval: defaultWorkerHeartbeatInterval, Accepted: true})
	}
	b.mu.Lock()
	active := b.requestsInFlight != 0
	exhausted := b.requestRevision == math.MaxUint64
	b.mu.Unlock()
	if exhausted {
		return nil, bindingAdmissionError(workerBindingUnavailableErrorKind, "registration request revision exhausted")
	}
	if active {
		return nil, bindingAdmissionError(workerBindingBusyErrorKind, "worker requests active; retry registration")
	}
	deadline := b.admissionDeadline
	if deadline == nil {
		deadline = func(ctx context.Context) (context.Context, context.CancelFunc) {
			return context.WithTimeout(ctx, workerBindingAdmissionBudget)
		}
	}
	preparation, cancel := deadline(ctx)
	defer cancel()
	candidate, err := b.constructBinding(id, root, engines, old)
	if err != nil {
		return nil, workerStorageInitError(fmt.Errorf("construct worker binding: %w", err))
	}
	candidate.stageOverrides = overrides
	candidate.continuation = continuation
	candidate.leaser.ConfigureContinuation(continuation)
	candidate.maxParallel = maxParallel
	candidate.workspaceProfile = profile
	candidate.workspaceKind = workspaceKind
	candidate.leaser.ConfigureExternalEffectWorkspaceKind(workspaceKind)
	candidate.runtimeLocator = runtimeLocator
	candidate.leaser.ConfigureExternalEffectRuntimeLocator(runtimeLocator)
	candidate.boundAdmissionContract = boundAdmissionContract
	candidate.leaser.ConfigureBoundAdmissionContract(boundAdmissionContract)
	if b.processDrainDeclared {
		if err := candidate.leaser.ConfigureProcessWorkspaceProfile(profile); err != nil {
			return nil, bindingAdmissionError(workerBindingUnavailableErrorKind, "invalid worker workspace profile")
		}
		if err := candidate.leaser.ConfigureProcessDrainPolicy("weft-local", maxParallel); err != nil {
			return nil, bindingAdmissionError(workerBindingUnavailableErrorKind, "invalid worker capacity policy")
		}
	}
	revision, err := b.prepareRegistration(preparation, old)
	if err != nil {
		if refusal := workerBindingHeldRefusal(err); refusal != nil {
			var dimensions []string
			if old.workerID != id {
				dimensions = append(dimensions, "worker identity")
			}
			if old.acquisitionRoot != root {
				dimensions = append(dimensions, "acquisition root")
			}
			if !slices.Equal(old.engines, engines) && (!b.processDrainDeclared || old.maxParallel == maxParallel) {
				dimensions = append(dimensions, "engine inventory")
			}
			if old.workspaceKind != workspaceKind {
				dimensions = append(dimensions, "workspace kind")
			}
			if old.runtimeLocator != runtimeLocator {
				dimensions = append(dimensions, "workspace runtime locator")
			}
			if old.boundAdmissionContract != boundAdmissionContract {
				dimensions = append(dimensions, "admission contract")
			}
			if b.processDrainDeclared {
				if old.maxParallel != maxParallel {
					dimensions = append(dimensions, "worker capacity")
				}
				if old.workspaceProfile != profile {
					dimensions = append(dimensions, "workspace drain profile")
				}
			}
			cause := "held binding"
			if len(dimensions) != 0 {
				cause = strings.Join(dimensions, " and ")
			}
			refusal.Message = cause + " change requires draining leases; release and retry"
		}
		return nil, err
	}
	if b.registrationPrepared != nil {
		b.registrationPrepared()
	}
	if !b.registrationGate.TryLock() {
		return nil, bindingAdmissionError(workerBindingBusyErrorKind, "worker requests active; retry registration")
	}
	b.mu.Lock()
	stale := b.binding != old || b.requestRevision != revision || b.requestsInFlight != 0 || preparation.Err() != nil
	exhausted = b.requestRevision == math.MaxUint64
	b.mu.Unlock()
	if stale || exhausted {
		b.registrationGate.Unlock()
		if exhausted {
			return nil, bindingAdmissionError(workerBindingUnavailableErrorKind, "registration request revision exhausted")
		}
		return nil, bindingAdmissionError(workerBindingBusyErrorKind, "registration evidence changed or expired; retry")
	}
	err = b.bindOwner(id, root, engines, candidate)
	if err == nil {
		b.markRegistered()
	}
	b.registrationGate.Unlock()
	if err != nil {
		return nil, workerProtocolError(hostproto.CodeStorageInitFailed, err.Error())
	}
	admitted, done := b.beginWorkerRequest(ctx)
	if b.requestBinding(admitted) == candidate {
		b.registrationAdvisory(admitted, candidate)
	}
	done()
	if old != nil && old.escalation != candidate.escalation {
		if err := old.escalation.close(); err != nil {
			slog.Warn("retire worker escalation store", "error", err)
		}
	}
	return marshalWorkerResult(coreworker.RegisterResponse{WorkerID: id, HeartbeatInterval: defaultWorkerHeartbeatInterval, Accepted: true})
}

func (b *daemonWorkerBackend) registrationAdvisory(ctx context.Context, fixed *workerBinding) {
	if fixed.acquisitionRoot != "" {
		if err := b.pruneRegisteredWorkspaces(ctx, fixed.acquisitionRoot, "startup"); err != nil {
			slog.Warn("worker startup worktree prune incomplete; deferred to next start", "error", err)
		}
	}
	if diagnostic, ok := b.store.(interface{ ReportLegacyCompletionLocks(context.Context) }); ok {
		diagnostic.ReportLegacyCompletionLocks(ctx)
	}
	b.pulseIfRegistered(ctx)
	b.startPeriodicWorktreePrune(ctx, fixed)
}

// prepareRegistration performs all evidence I/O on the read side. A crossing
// ordinary request invalidates this inventory at final publication via revision.
func (b *daemonWorkerBackend) prepareRegistration(ctx context.Context, fixed *workerBinding) (uint64, error) {
	b.registrationGate.RLock()
	defer b.registrationGate.RUnlock()
	b.mu.Lock()
	if b.binding != fixed || b.requestsInFlight != 0 {
		b.mu.Unlock()
		return 0, bindingAdmissionError(workerBindingBusyErrorKind, "registration evidence busy; retry")
	}
	revision := b.requestRevision
	captures := make([]workerExecution, 0, len(b.executions))
	for _, capture := range b.executions {
		if ctx.Err() != nil {
			b.mu.Unlock()
			return 0, bindingAdmissionError(workerBindingBusyErrorKind, "registration preparation expired; retry")
		}
		captures = append(captures, capture)
	}
	b.mu.Unlock()
	unavailable := func() (uint64, error) {
		return 0, bindingAdmissionError(workerBindingUnavailableErrorKind, "cannot establish worker lease release")
	}
	busy := func() (uint64, error) {
		return 0, bindingAdmissionError(workerBindingBusyErrorKind, "registration preparation expired; retry")
	}
	if fixed == nil || fixed.leaser == nil {
		return unavailable()
	}
	if b.processDrainDeclared {
		held := false
		err := storage.ReadTx(ctx, b.store, func(tx storage.Store) error {
			reader, ok := tx.(storage.ProcessHoldReader)
			if !ok {
				return errors.New("process hold reader unavailable")
			}
			holds, e := reader.ListProcessHolds(ctx)
			if e != nil {
				return e
			}
			for _, h := range holds {
				if h.WorkerID == fixed.workerID && h.CapacityState == "held" {
					held = true
				}
			}
			return nil
		})
		// An exhausted budget is contention, not an unreadable store.
		if ctx.Err() != nil {
			return busy()
		}
		if err != nil {
			return unavailable()
		}
		if held {
			return 0, bindingAdmissionError(workerBindingHeldErrorKind, "worker identity or root change requires draining leases; release and retry")
		}
	}
	for _, capture := range captures {
		if ctx.Err() != nil {
			return busy()
		}
		if capture.pendingMutations != 0 {
			return unavailable()
		}
		if capture.workerID != fixed.workerID || capture.root != fixed.acquisitionRoot {
			continue
		}
		n, err := strconv.ParseInt(capture.storageRef.Generation, 10, 64)
		if capture.pendingMutations != 0 || capture.storageRef.Token == "" || err != nil || n <= 0 || strconv.FormatInt(n, 10) != capture.storageRef.Generation {
			return unavailable()
		}
		reason, err := fixed.leaser.CheckLeaseRef(ctx, capture.storageRef)
		if ctx.Err() != nil {
			return busy()
		}
		if err != nil {
			return unavailable()
		}
		if reason == "" {
			return 0, bindingAdmissionError(workerBindingHeldErrorKind, "worker identity or root change requires draining leases; release and retry")
		}
		switch reason {
		case executor.LeaseLossExpired, executor.LeaseLossNotFound, executor.LeaseLossOwnerMismatch, executor.LeaseLossRenewalRefused:
		default:
			return unavailable()
		}
	}
	reader, ok := b.store.(storage.QueueReader)
	if !ok {
		return unavailable()
	}
	rows, err := reader.ListQueueRows(ctx, storage.QueueReadFilter{Statuses: []string{"leased"}, Limit: math.MaxInt})
	if ctx.Err() != nil {
		return busy()
	}
	if err != nil {
		return unavailable()
	}
	now := time.Now().UTC()
	if b.admissionNow != nil {
		now = b.admissionNow().UTC()
	}
	for _, row := range rows {
		if ctx.Err() != nil {
			return busy()
		}
		if row.ID == "" || row.TaskID == "" || row.Status != "leased" || row.LeasedBy == nil || *row.LeasedBy == "" {
			return unavailable()
		}
		if *row.LeasedBy != fixed.workerID {
			continue
		}
		if row.LeaseExpiresAt == nil {
			return unavailable()
		}
		if row.LeaseExpiresAt.After(now) {
			return 0, bindingAdmissionError(workerBindingHeldErrorKind, "worker identity or root change requires draining leases; release and retry")
		}
	}
	if ctx.Err() != nil {
		return busy()
	}
	return revision, nil
}

func (b *daemonWorkerBackend) handleLease(ctx context.Context, params json.RawMessage) (json.RawMessage, error) {
	p, err := daemonproto.DecodeWorkerLeaseParamsForRecovery(params)
	if err != nil {
		return nil, err
	}
	if err = b.canceledPendingLease(ctx); err != nil {
		return nil, err
	}
	if err = b.verifyProcessRecoveryHost(ctx, p.ProcessHost); err != nil {
		return nil, err
	}
	ctx = sqlite.WithProcessRecoverySelection(ctx, p.ProcessHost)
	ctx, done := b.beginWorkerRequest(ctx)
	defer done()
	fixed := b.requestBinding(ctx)
	b.mu.Lock()
	registered := b.registered
	b.mu.Unlock()
	if !registered {
		return nil, workerProtocolError(hostproto.CodeNotRegistered, "worker_lease requires registration before grant")
	}
	return b.leasePrepared(ctx, fixed, p.RunContractVersion)
}
