package worker

import (
	"context"
	"errors"
	"log/slog"
	"math/rand/v2"
	"sync"
	"time"

	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
	coreplugin "wefthq.dev/weft/core/plugin"
)

// WorkerLoop polls a task leaser and executes tasks via RunnerRuntime.
// It manages registration, heartbeating, lease polling with backoff, and
// concurrent task execution bounded by a semaphore.
// TaskLocker sets and clears the completion lock on tasks. When a worker
// leases a task, it locks it to prevent executors from bypassing gate
// evaluation by calling `weft tasks complete` directly.
type TaskLocker interface {
	LockTask(ctx context.Context, taskID, lockerID string) error
	UnlockTask(ctx context.Context, taskID, lockerID string) error
}

type WorkerLoop struct {
	capabilityFactory RunCapabilityFactory
	leaser            TaskLeaser
	leaseWorkspace    *leaseWorkspaceProvisioner
	reporter          executor.TaskSource
	lifecycle         WorkerLifecycle
	engineFactory     EngineFactory
	provisioner       executor.Provisioner
	gateRunner        executor.GateRunnerIface
	workflowRunner    *WorkflowRunner
	wrapSink          func(executor.EventSink) executor.EventSink
	taskLocker        TaskLocker
	identity          WorkerIdentity
	maxParallel       int
	pollInterval      time.Duration
	backoffMax        time.Duration
	heartbeatTicker   workerTickerFactory

	// sem limits concurrent task execution.
	sem chan struct{}

	gateRetryMax       int
	gateRetryBaseDelay time.Duration

	checkpointProvisioner executor.Provisioner         // original provider during startup replay
	checkpointStore       executor.CheckpointStore     // optional; propagated to RunnerRuntime and WorkflowRunner
	workspaceDehydrator   executor.WorkspaceDehydrator // optional; propagated to WorkflowRunner for checkpoint workspace upload
	workspaceRehydrator   executor.WorkspaceRehydrator // optional; used in checkpoint resume to rehydrate missing workspaces

	// reregister is signalled by heartbeatLoop when it receives
	// ErrNotRegistered (e.g. 401). The poll loop selects on it to
	// trigger re-registration without waiting for the next LeaseTask.
	runs                      *leaseRuns
	leaseLossObserver         LeaseLossObserver
	reregister                chan struct{}
	terminalReportRefusedHook TerminalReportRefusedHook
	terminalRejectionObserver func(string, string) error
}

// SetTaskLocker configures the completion lock for worker-dispatched tasks.
func (w *WorkerLoop) SetTaskLocker(locker TaskLocker) {
	w.taskLocker = locker
}

// SetRunEventObserver decorates each acquisition's existing reporting sink.
// The observer must preserve physical receipts and errors. Call before Run.
func (w *WorkerLoop) SetRunEventObserver(wrap func(executor.EventSink) executor.EventSink) {
	w.wrapSink = wrap
}

// NewWorkerLoop creates a WorkerLoop with the given dependencies.
// maxParallel is clamped to a minimum of 1. pollInterval defaults to 5s
// if zero. backoffMax defaults to 30s if zero.
func NewWorkerLoop(
	leaser TaskLeaser,
	reporter executor.TaskSource,
	lifecycle WorkerLifecycle,
	engineFactory EngineFactory,
	provisioner executor.Provisioner,
	gateRunner executor.GateRunnerIface,
	identity WorkerIdentity,
	maxParallel int,
	pollInterval time.Duration,
	backoffMax time.Duration,
) *WorkerLoop {
	if maxParallel < 1 {
		maxParallel = 1
	}
	if pollInterval <= 0 {
		pollInterval = 5 * time.Second
	}
	if backoffMax <= 0 {
		backoffMax = 30 * time.Second
	}

	wfRunner := NewWorkflowRunner(reporter, engineFactory, provisioner, gateRunner)

	return &WorkerLoop{
		leaser:          leaser,
		reporter:        reporter,
		lifecycle:       lifecycle,
		engineFactory:   engineFactory,
		provisioner:     provisioner,
		gateRunner:      gateRunner,
		workflowRunner:  wfRunner,
		identity:        identity,
		maxParallel:     maxParallel,
		pollInterval:    pollInterval,
		backoffMax:      backoffMax,
		heartbeatTicker: newWorkerTicker,
		sem:             make(chan struct{}, maxParallel),
		reregister:      make(chan struct{}, 1),
		runs:            &leaseRuns{handles: make(map[string]*LeaseHandle), wake: make(chan struct{}, 1)},
	}
}

// SetGateRetryConfig configures gate timeout retries for both runners.
// Non-positive values use the defaults. Must be called before Run.
func (w *WorkerLoop) SetGateRetryConfig(max int, baseDelay time.Duration) {
	w.gateRetryMax = max
	w.gateRetryBaseDelay = baseDelay
	w.workflowRunner.SetGateRetryConfig(max, baseDelay)
}

// SetCheckpointStore injects a CheckpointStore into both the WorkflowRunner
// and is propagated to RunnerRuntime instances created in runTask.
// Must be called before Run.
func (w *WorkerLoop) SetCheckpointStore(store executor.CheckpointStore) {
	w.checkpointStore = store
	w.workflowRunner.SetCheckpointStore(store)
}

// SetWorkspaceDehydrator injects a WorkspaceDehydrator into both the WorkerLoop
// (for cleanup) and the WorkflowRunner (for checkpoint save). When set, workspace
// state is uploaded to durable storage on checkpoint save. Must be called before Run.
func (w *WorkerLoop) SetWorkspaceDehydrator(d executor.WorkspaceDehydrator) {
	w.workspaceDehydrator = d
	w.workflowRunner.SetWorkspaceDehydrator(d)
}

// SetWorkspaceRehydrator injects a WorkspaceRehydrator used during checkpoint
// resume to download and extract workspaces from durable storage when the local
// path is missing. Must be called before Run.
func (w *WorkerLoop) SetWorkspaceRehydrator(r executor.WorkspaceRehydrator) {
	w.workspaceRehydrator = r
}

// SetClassifier injects a ViolationClassifier into the WorkflowRunner.
// Must be called before Run.
func (w *WorkerLoop) SetClassifier(c gate.ViolationClassifier) {
	w.workflowRunner.SetClassifier(c)
}

// SetRetryPolicyProvider injects the plugin-supplied policy provider
// into the WorkflowRunner. Wires the active plugin's human-decision classification
// (ActionClass / RequestEscalation / Question / Options) to the
// runner's retry/escalation logic. Must be called before Run.
func (w *WorkerLoop) SetRetryPolicyProvider(p RetryPolicyProvider) {
	w.workflowRunner.SetRetryPolicyProvider(p)
}

// SetOmegaQuerier injects an OmegaQuerier into the WorkflowRunner.
// Must be called before Run.
func (w *WorkerLoop) SetOmegaQuerier(q OmegaQuerier) {
	w.workflowRunner.SetOmegaQuerier(q)
}

// SetPromptContextExtractor injects the plugin-supplied prompt-context
// extractor into the WorkflowRunner. Wires the active plugin's task-spec
// shape knowledge (used to read prompt fields and inject the augmented
// description) to the runner. Must be called before Run.
func (w *WorkerLoop) SetPromptContextExtractor(e PromptContextExtractor) {
	w.workflowRunner.SetPromptContextExtractor(e)
}

// Run registers with the worker lifecycle, starts a heartbeat goroutine, then
// polls for tasks until ctx is cancelled. Shutdown waits up to five seconds
// for execution and loss cleanup to drain before returning an explicit error.
// In a running embedder, core-owned transports stay open until actual drain.
// A CLI caller may close its manager and exit after receiving the cutoff error.
//
// The heartbeat goroutine runs on a separate context so it continues
// signalling liveness while in-flight tasks drain during shutdown. Task
// goroutines receive per-acquisition contexts. Shutdown cancels unfinished work
// immediately; explicitly prepared final delivery keeps its original bound.
//
// A refused terminal report fails only its task: Run logs at ERROR, increments
// GlobalWorkerMetrics, invokes the optional TerminalReportRefusedHook, and keeps
// polling when the hook is absent or returns nil. Only a non-nil hook result stops
// polling; Run returns that exact error after draining, even if ctx also cancels.
// Startup resume follows the same policy. Run's ordinary nil shutdown return is
// a service-lifetime result, not a claim that every task completed successfully.
// An undelivered prepared shutdown outcome instead returns a task-naming error.
func (w *WorkerLoop) Run(ctx context.Context) (runErr error) {
	if err := checkProcessGroupAdmission(execproc.ProcessGroupsSupported()); err != nil {
		return err
	}
	ctx, stopPolling := context.WithCancel(ctx)
	defer stopPolling()
	var hookOnce sync.Once
	var firstHookErr error
	var hookMu sync.Mutex
	stopForHook := func(err error) {
		if err == nil {
			return
		}
		captured := false
		hookOnce.Do(func() { hookMu.Lock(); firstHookErr = err; hookMu.Unlock(); captured = true; stopPolling() })
		if !captured {
			slog.Error("additional terminal report hook error", "error", err)
		}
	}

	var hbWg sync.WaitGroup
	hbCtx := context.Background()
	hbCancel := func() {}

	if w.lifecycle != nil {
		// Register with worker lifecycle if available. A coordinator that is
		// busy asked for the same registration again, so the first one waits
		// and retries exactly as re-registration does below. Any other error
		// is final.
		var resp RegisterResponse
		for {
			var err error
			resp, err = w.lifecycle.Register(ctx, w.identity)
			if err == nil {
				break
			}
			if !errors.Is(err, executor.ErrRegistrationBusy) {
				// A cancellation of the caller's own context while Register was in
				// flight is an ordinary shutdown, not a failure. The provider may
				// still have recorded the registration even though we never saw the
				// reply, so release it through the same Close the drain path uses.
				// The deferred shutdown is not installed yet, so this is the only
				// Close call. A non-context error is returned unchanged even when
				// the caller's context happens to be done: a real transport or
				// protocol failure must not be mistaken for a clean stop.
				if ctx.Err() != nil && isContextError(err) {
					slog.Info("worker stopped during registration", "worker_id", w.identity.WorkerID)
					if closeErr := w.lifecycle.Close(); closeErr != nil {
						slog.Warn("worker lifecycle close failed", "error", closeErr)
					}
					return nil
				}
				return err
			}
			slog.Warn("worker registration busy, retrying", "error", err)
			if !w.waitPoll(ctx, jitter(w.pollInterval)) {
				return nil
			}
		}
		if !resp.Accepted {
			return errors.New("worker registration rejected")
		}

		w.runs.mu.Lock()
		w.runs.cadence = resp.HeartbeatInterval
		w.runs.mu.Unlock()
		slog.Info("worker registered",
			"worker_id", resp.WorkerID,
			"engines", w.identity.Engines,
			"max_parallel", w.maxParallel,
			"heartbeat_interval", resp.HeartbeatInterval,
		)

		// Heartbeat goroutine runs on its own context so it keeps running
		// while in-flight tasks drain during shutdown.
		hbCtx, hbCancel = context.WithCancel(context.Background())
		if resp.HeartbeatInterval > 0 {
			timer := execproc.TimeoutSourceFromContext(ctx, "worker-heartbeat")
			hbWg.Add(1)
			go func() {
				defer hbWg.Done()
				w.heartbeatLoop(hbCtx, resp.HeartbeatInterval, timer)
			}()
		}
	}

	// Execution contexts inherit caller cancellation immediately.
	taskCtx, taskCancel := context.WithCancel(ctx)

	// Track in-flight tasks.
	var wg sync.WaitGroup

	// Deferred shutdown runs exactly once when Run returns. Order:
	// 1. Wait for in-flight tasks to finish.
	// 2. Stop heartbeat (no more liveness needed).
	// 3. Close lifecycle (release transport resources).
	defer func() {
		slog.Info("worker shutting down, waiting for in-flight tasks")
		taskCancel()
		for _, h := range w.snapshotHandles() {
			h.localStop(context.Cause(taskCtx))
		}

		drained := make(chan struct{})
		go func() {
			wg.Wait()
			w.runs.cleanup.Wait()
			hbCancel()
			hbWg.Wait()
			if w.lifecycle != nil {
				if err := w.lifecycle.Close(); err != nil {
					slog.Warn("worker lifecycle close failed", "error", err)
				}
			}
			close(drained)
		}()
		timer := time.NewTimer(workerDrainBudget)
		defer timer.Stop()
		select {
		case <-drained:
			slog.Info("worker shutdown complete")
			// Writers have drained; reading their hook result is now synchronized.
			hookMu.Lock()
			if firstHookErr != nil {
				runErr = firstHookErr
			}
			hookMu.Unlock()
		case <-timer.C:
			runErr = errors.New("worker execution drain unconfirmed after 5s; transports retained until drain finishes")
			slog.Error("worker execution drain unconfirmed")
		}
		hookMu.Lock()
		if firstHookErr != nil && !errors.Is(runErr, firstHookErr) {
			runErr = errors.Join(runErr, firstHookErr)
		}
		hookMu.Unlock()
		runErr = withDeliveryError(runErr, w.runs.undeliveredError())
	}()

	// Cleanup is installed before startup hooks can ask the worker to stop.
	startupDone := make(chan error, 1)
	wg.Add(1)
	go func() { defer wg.Done(); startupDone <- w.resumePendingCheckpoints(ctx) }()
	select {
	case err := <-startupDone:
		if err != nil {
			stopForHook(err)
			return err
		}
	case <-ctx.Done():
		return nil
	}

	// Poll loop.
	backoff := w.pollInterval

	for {
		select {
		case <-ctx.Done():
			return nil
		default:
		}

		// Check if heartbeat detected a registration issue.
		select {
		case <-w.reregister:
			slog.Warn("heartbeat detected registration issue, re-registering")
			if w.lifecycle == nil {
				continue
			}
			regResp, regErr := w.lifecycle.Register(ctx, w.identity)
			if regErr == nil && !regResp.Accepted {
				regErr = errors.New("worker re-registration rejected")
			}
			if regErr == nil {
				w.runs.mu.Lock()
				w.runs.cadence = regResp.HeartbeatInterval
				w.runs.mu.Unlock()
			}
			if regErr != nil {
				slog.Error("re-registration failed", "error", regErr)
				if !w.waitPoll(ctx, jitter(w.pollInterval)) {
					return nil
				}
			} else {
				slog.Info("worker re-registered successfully",
					"worker_id", regResp.WorkerID,
					"heartbeat_interval", regResp.HeartbeatInterval,
				)
			}
			continue
		default:
		}

		// Acquire semaphore slot BEFORE polling. This ensures we never
		// lease a task we can't execute immediately, which would block
		// other workers from picking it up.
		select {
		case w.sem <- struct{}{}:
		case <-ctx.Done():
			return nil
		}

		if ctx.Err() != nil {
			<-w.sem
			return nil
		}
		lease, err := w.leaser.LeaseTask(ctx)
		if err != nil {
			// Release semaphore — we didn't get a task.
			<-w.sem

			if errors.Is(err, executor.ErrNoTasks) {
				// Exponential backoff capped at backoffMax.
				backoff = minDuration(backoff*2, w.backoffMax)
				slog.Debug("no tasks available", "next_poll", backoff)
				if backoff <= 0 {
					backoff = w.pollInterval
				}
				if !w.waitPoll(ctx, jitter(backoff)) {
					return nil
				}
				continue
			}
			if errors.Is(err, executor.ErrNotRegistered) || errors.Is(err, executor.ErrUnhealthy) {
				slog.Warn("worker unhealthy, re-registering", "error", err)
				if w.lifecycle == nil {
					continue
				}
				regResp, regErr := w.lifecycle.Register(ctx, w.identity)
				if regErr == nil && !regResp.Accepted {
					regErr = errors.New("worker re-registration rejected")
				}
				if regErr == nil {
					w.runs.mu.Lock()
					w.runs.cadence = regResp.HeartbeatInterval
					w.runs.mu.Unlock()
				}
				if regErr != nil {
					slog.Error("re-registration failed", "error", regErr)
					if !w.waitPoll(ctx, jitter(w.pollInterval)) {
						return nil
					}
				} else {
					slog.Info("worker re-registered successfully",
						"worker_id", regResp.WorkerID,
						"heartbeat_interval", regResp.HeartbeatInterval,
					)
				}
				continue
			}
			if ctx.Err() != nil {
				return nil
			}
			slog.Warn("lease poll error", "error", err)
			if !w.waitPoll(ctx, jitter(w.pollInterval)) {
				return nil
			}
			continue
		}

		// Reset backoff on successful lease.
		backoff = w.pollInterval
		slog.Info("task leased", "task_id", lease.TaskID, "engine", lease.RequiredEngine)

		lease, handle, captureErr := w.captureExecution(taskCtx, lease, func() { <-w.sem })
		if captureErr != nil {
			slog.Warn("lease run admission refused", "error", captureErr)
			if !w.waitPoll(ctx, jitter(w.pollInterval)) {
				return nil
			}
			continue
		}
		wg.Add(1)
		go func(lease *executor.TaskLease) {
			defer wg.Done()
			w.runCapturedTask(ctx, handle, lease, stopForHook, sleepOrDone)
		}(lease)
	}
}

// isContextError reports whether err is a context cancellation or deadline
// error. A non-context error keeps its own identity even when the caller's
// context happens to be done, so a genuine transport or protocol failure is
// never mistaken for an ordinary shutdown.
func isContextError(err error) bool {
	return errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)
}

// sleepOrDone blocks for the given duration or until ctx is cancelled.
// Returns true if the sleep completed normally, false if cancelled.
func sleepOrDone(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

// heartbeatLoop sends heartbeats at the given interval until ctx is cancelled.
// When the lifecycle returns ErrNotRegistered (e.g. 401 Unauthorized), it sends
// a non-blocking signal on w.reregister so the poll loop can re-register.
func (w *WorkerLoop) heartbeatLoop(ctx context.Context, interval time.Duration, timer execproc.TimeoutSource) {
	ticks, stop := w.heartbeatTicker(interval, timer)
	defer stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticks:
			response, err := w.lifecycle.Heartbeat(ctx)
			if ctx.Err() == nil {
				w.consumeHeartbeat(response, err)
				if err == nil && response.OK {
					w.renewLiveLeases()
				}
			}
			if err != nil {
				if ctx.Err() != nil {
					return
				}
				slog.Warn("heartbeat failed", "error", err)
				if errors.Is(err, executor.ErrNotRegistered) || errors.Is(err, executor.ErrUnhealthy) {
					select {
					case w.reregister <- struct{}{}:
					default:
					}
				}
			}
		}
	}
}

// runTask dispatches a leased task. If the lease includes a WorkflowSpec,
// it delegates to the WorkflowRunner for multi-stage execution. Otherwise,
// it falls back to the existing single-task RunnerRuntime path.
func (w *WorkerLoop) runTaskBody(ctx context.Context, lease *executor.TaskLease) error {
	// Private compatibility entry for fixtures which intentionally bypass pool
	// admission. Production fresh runs enter runTask and RunOnce.
	if w.leaseWorkspace != nil {
		defer w.leaseWorkspace.closeObservation()
	}
	handle, _ := ctx.Value(leaseHandleKey{}).(*LeaseHandle)
	d := &runExecutionDeps{source: w.reporter, provisioner: w.provisioner, factory: w.engineFactory, gates: w.gateRunner, checkpoints: w.checkpointStore, gateRetryMax: w.gateRetryMax, gateRetryBaseDelay: w.gateRetryBaseDelay, workflow: w.workflowRunner, workspace: w.leaseWorkspace, locker: w.taskLocker}
	return w.runOnceExecutor().runBody(ctx, lease, handle, w.leaser, d)
}

// workerCancellationError identifies interrupted work before fallback reporting.
// Callers must preserve typed report/refusal outcomes before consulting it.
func workerCancellationError(ctx context.Context, err error) error {
	err = executor.ResolveRunOutcome(ctx, err)
	if errors.Is(err, executor.ErrLeaseLost) {
		return err
	}
	if ctxErr := ctx.Err(); ctxErr != nil {
		return ctxErr
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	return nil
}

// jitter returns a duration randomly distributed in [base/2, base*3/2].
// Returns base unchanged if base <= 0 to avoid panic in rand.Int64N.
func jitter(base time.Duration) time.Duration {
	if base <= 0 {
		return base
	}
	half := base / 2
	return half + time.Duration(rand.Int64N(int64(base)))
}

// minDuration returns the smaller of a and b.
func minDuration(a, b time.Duration) time.Duration {
	if a < b {
		return a
	}
	return b
}

// WorkflowFailureReason classifies workflow execution failures for task
// failure reporting.
func WorkflowFailureReason(err error) string {
	if executor.IsEngineSelectionError(err) {
		return err.Error()
	}
	var workspace *executor.WorkspaceProvisionError
	if errors.As(err, &workspace) {
		return workspace.Error()
	}
	var publication *executor.FleetGitPublicationError
	if errors.As(err, &publication) {
		return publication.Reason()
	}
	if coreplugin.IsPluginCrash(err) {
		return "PLUGIN_CRASH: " + err.Error()
	}
	return "WORKFLOW_FAILED: " + err.Error()
}

func workflowFailureReason(err error) string {
	return WorkflowFailureReason(err)
}
