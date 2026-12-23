package pluginserver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"
	"unicode/utf8"
	"wefthq.dev/weft/internal/worker/runtimepath"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/daemonproto"
	coreworker "wefthq.dev/weft/core/worker"
	hostproto "wefthq.dev/weft/internal/daemon/daemonproto"
	daemonesc "wefthq.dev/weft/internal/daemon/escalation"
	manifestplugin "wefthq.dev/weft/internal/plugin"
	weftlocal "wefthq.dev/weft/plugins/weft-local"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/runtimeinit"
	"wefthq.dev/weft/plugins/weft-local/internal/service"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
	"wefthq.dev/weft/plugins/weft-local/internal/storeinit"
)

// The worker protocol wire contract (method names, param/result structs,
// error codes) is the shared declaration in internal/daemon/daemonproto —
// imported by this handler AND the host client
// (internal/cli/daemon_worker_plugin_backend.go) so the two sides cannot
// drift. The worker_lease response is built via
// daemonproto.WorkerLeaseResultFromTaskLease directly from the fully-hydrated
// executor.TaskLease the queue produces — no separate hydrate round-trip; the
// task_spec is the Quest JSON frozen at enqueue time. TaskToken
// is intentionally left empty: local mode never mints one.

// defaultWorkerHeartbeatInterval is the cadence the plugin asks workers to
// heartbeat at. Local mode has no health-based reaping, but the host client
// reads this field, so a sane default keeps the contract honest.
const defaultWorkerHeartbeatInterval = 30 * time.Second

// worktreePruneInterval spreads advisory sweeps over many heartbeat intervals
// and leaves ample time for each pass's worktreePruneBudget to elapse.
const worktreePruneInterval = 5 * time.Minute

// maxWorkerOutputNoteBytes matches the engine output-tail ring bound
// documented in core/executor/runtime_output.go. It bounds per-row
// task_progress growth at the 30s flush cadence as a storage-boundary defense
// independent of producer discipline.
const maxWorkerOutputNoteBytes = 64 * 1024

// daemonWorkerBackend owns mutable request/receipt state and one published binding.
type daemonWorkerBackend struct {
	runtimeInputs             runtimepath.Inputs
	processDrainDeclared      bool
	noEngineLaunchDeclared    bool
	caps                      *weftlocal.DaemonCapabilities
	store                     storage.Store
	deliveryStore             storage.Store
	deliveryError             *error
	mu                        sync.Mutex
	registrationGate          sync.RWMutex
	leaseAdmission            sync.Mutex // Acquisition and uncertain-result resolution only.
	uncertainLease            *preparedWorkerLease
	binding                   *workerBinding
	scoped                    bool // Transaction overlays already belong to an admitted request.
	registered                bool
	requestRevision           uint64
	requestsInFlight          uint64
	admissionDeadline         func(context.Context) (context.Context, context.CancelFunc)
	admissionNow              func() time.Time
	captureProcessHost        func(context.Context) (daemonproto.ProcessHostIdentity, error)
	pruneTimeout              func(context.Context, time.Duration) (context.Context, context.CancelFunc)
	pruneTicks                func(time.Duration) (<-chan time.Time, func())
	pruneRemove               worktreePruneRemover
	pruneTicker               *worktreePruneSchedule // Guarded by mu.
	prunePass                 sync.Mutex
	registrationPrepared      func()             // Instance-local barrier before final admission.
	leasePreparationProbe     func(string) error // Instance-local preparation failure seam.
	renewalRebound            func()             // Instance-local barrier before cold capture publication.
	buildBinding              func(string, string, []string, *workerBinding) (*workerBinding, error)
	taskSvcOpts               []service.TaskServiceOption
	executions                map[string]workerExecution
	settledExecutions         []string
	executionBindingsRequired bool
}

// newRootTaskService gives all daemon bridges the same root-scoped transition
// policy as bootstrap. Rebuilding for a new worker root also supplies a fresh
// definition lookup and carries forward the worker's escalation-pause option.
func newRootTaskService(store storage.Store, root string, extra ...service.TaskServiceOption) *service.TaskService {
	return runtimeinit.NewDaemonTaskService(store, root, extra...)
}

// errStoreLacksEscalationPause refuses a worker backend over a store that cannot
// commit an escalation pause atomically with its queue row.
var errStoreLacksEscalationPause = errors.New("local daemon worker requires a store that commits an escalation pause atomically with its queue row")

// newDaemonWorkerBackend constructs the backend from the plugin's open store.
// The leaser is built through the plugin-owned DaemonCapabilities task-leaser
// factory, which resolves the SAME SQLite store the storage and enqueue
// handlers use (exactly one opener of the DB file — avoids the schema-version
// mismatch class of bug where a second opener ran an older schema against the
// same file). No raw *sql.DB crosses the plugin boundary into this bridge.
//
// The daemon escalation store (.weft/daemon.db) is opened LAZILY on the first
// worker_escalate call, not at boot: escalation is a rare branch, and eagerly
// opening (and creating) a second DB file for every plugin process — including
// processes booted with no project root, e.g. the out-of-process e2e harness —
// is both wasteful and a boot-fragility hazard.
//
// Construction fails outright when the plugin's store does not serve the
// escalation-pause port: only the local SQLite store can commit a worker
// pause atomically with its queue row, and a store that cannot would silently
// degrade to two commits — the leaked-lease defect this backend exists to
// close. The production store (the lazy local SQLite store) implements the
// port, so this can only fire for a caller that injected a foreign store.
func newDaemonWorkerBackend(p *weftlocal.Plugin, initialize ...func() error) (*daemonWorkerBackend, error) {
	store := p.Store()
	escalationPause, ok := store.(storage.EscalationPauseStore)
	if !ok {
		return nil, errStoreLacksEscalationPause
	}

	caps := p.DaemonCapabilities()
	root := caps.ProjectRoot()
	// WORKER-ONLY options. A worker's pause ends a queue lease, so the pause
	// must commit atomically with that queue row's terminal transition. Every
	// other TaskService in this plugin must NOT opt in: an interactive pause
	// holds no queue lease, and terminalizing a row it does not own would cancel
	// unrelated pending work. They are kept on the backend so the register-time
	// rebuild (buildWorkerBinding) installs them too.
	taskSvcOpts := []service.TaskServiceOption{service.WithEscalationPauseStore(escalationPause)}
	b := &daemonWorkerBackend{runtimeInputs: p.RuntimeInputs(), caps: caps, store: store, taskSvcOpts: taskSvcOpts,
		admissionDeadline: func(ctx context.Context) (context.Context, context.CancelFunc) {
			return context.WithTimeout(ctx, workerBindingAdmissionBudget)
		}, admissionNow: func() time.Time { return time.Now().UTC() }, pruneTimeout: context.WithTimeout,
		pruneTicks: func(interval time.Duration) (<-chan time.Time, func()) {
			ticker := time.NewTicker(interval)
			return ticker.C, ticker.Stop
		},
		pruneRemove: executor.RemoveManagedWorktreeTree,
	}
	manifest, err := manifestplugin.ParseManifest(weftlocal.ManifestYAML)
	if err != nil {
		return nil, err
	}
	var recovery, noEngineLaunch bool
	for _, c := range manifest.Components.Get("daemon").Capabilities {
		switch c.Name {
		case daemonproto.CapabilityProcessDrainHold:
			b.processDrainDeclared = true
		case daemonproto.CapabilityProcessDrainRecovery:
			recovery = true
		case daemonproto.CapabilityProcessDrainNoEngineLaunch:
			noEngineLaunch = true
		}
	}
	b.noEngineLaunchDeclared = b.processDrainDeclared && recovery && noEngineLaunch
	initial, err := b.constructBinding(defaultPlaceholderWorkerID, "", nil, &workerBinding{root: root})
	if err != nil {
		return nil, fmt.Errorf("daemon worker backend: %w", err)
	}
	b.binding = initial
	startup := b.reconcileWorkerEscalations
	if len(initialize) == 1 && initialize[0] != nil {
		startup = initialize[0]
	}
	if err := startup(); err != nil {
		return nil, err
	}
	return b, nil
}

// defaultPlaceholderWorkerID is the pre-register lease owner. It is overwritten
// by the registered worker_id on the first worker_register.
const defaultPlaceholderWorkerID = "weft-local-worker"

// lazyDaemonWorkerBackend defers construction of the real daemonWorkerBackend
// (which opens the plugin's SQLite store via the DaemonCapabilities leaser
// factory) until the FIRST worker_*
// request. RegisterDaemonWorkerHandlers used to build the backend eagerly at
// registration, which forced the store open during the stdio handshake — fatal
// when the local .weft/sdlc.db is foreign/incompatible, and pointless in cloud
// mode where weft-local is not the storage backend and no worker_* request ever
// arrives.
//
// The build result is latched ONLY on success. On failure nothing is latched:
// the inner lazyStore owns fatal-vs-transient classification (it latches and
// re-returns a fatal IncompatibleDatabaseError cheaply, and lets a transient
// failure be retried), so this layer re-invoking build() after a failure costs
// nothing when the failure is fatal and enables recovery when it is transient.
// A sync.Once here would re-latch the inner transient failure for the process
// lifetime — the same defect, one layer up. A foreign DB therefore still yields
// the same clear STORAGE_INIT_FAILED error (carrying the underlying
// IncompatibleDatabaseError) on every worker_* call.
//
// The success latch is deliberate: delegating every resolve through the inner
// LazyHandle would cache the opened store but reconstruct the worker backend
// (discarding its registration/binding and request state) on each request.
// Pinned by TestLazyDaemonWorkerBackend_LatchesSuccessAndDoesNotRebuild
// (success reuse), TestLazyDaemonWorkerBackend_RetriesTransientError (transient
// retry), TestLazyDaemonWorkerBackend_DoesNotLatchFailure and
// TestLazyDaemonWorkerBackend_IncompatibleDBStaysFatalThroughHandler (fatal not
// re-latched here), and TestLazyDaemonWorkerBackend_CloseBeforeOpen (terminal
// closure).
type lazyDaemonWorkerBackend struct {
	plugin  *weftlocal.Plugin
	mu      sync.Mutex
	backend *daemonWorkerBackend

	// build constructs the real backend. Production sets it to
	// newDaemonWorkerBackend in RegisterDaemonWorkerHandlers; tests inject a
	// fake to exercise transient-vs-fatal classification without a filesystem.
	// It is never nil in production.
	build func() (*daemonWorkerBackend, error)
}

// resolve builds the real backend on first successful use. A failed build is
// not latched; see the type doc comment.
func (l *lazyDaemonWorkerBackend) resolve() (*daemonWorkerBackend, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.backend != nil {
		return l.backend, nil
	}
	b, err := l.build()
	if err != nil {
		return nil, err
	}
	l.backend = b
	return b, nil
}

// dispatch resolves the backend and invokes the chosen handler, mapping a
// store-open failure to a clear STORAGE_INIT_FAILED protocol error.
func (l *lazyDaemonWorkerBackend) dispatch(
	ctx context.Context,
	params json.RawMessage,
	pick func(*daemonWorkerBackend) func(context.Context, json.RawMessage) (json.RawMessage, error),
) (json.RawMessage, error) {
	b, err := l.resolve()
	if err != nil {
		return nil, workerStorageInitError(fmt.Errorf("failed to initialize local storage: %w", err))
	}
	return pick(b)(ctx, params)
}

func (l *lazyDaemonWorkerBackend) dispatchWrite(
	ctx context.Context,
	params json.RawMessage,
	pick func(*daemonWorkerBackend) func(context.Context, json.RawMessage) (json.RawMessage, error),
) (json.RawMessage, error) {
	if err := l.plugin.DaemonCapabilities().PrepareWorkerStoreWrite(ctx); err != nil {
		return nil, workerStorageInitError(fmt.Errorf("failed to initialize local storage: %w", err))
	}
	return l.dispatch(ctx, params, pick)
}

func (l *lazyDaemonWorkerBackend) admitStoreRead(ctx context.Context) (bool, error) {
	absent, err := l.plugin.DaemonCapabilities().StoreReadAbsent(ctx)
	if err != nil {
		return false, workerStorageInitError(fmt.Errorf("failed to initialize local storage: %w", err))
	}
	return absent, nil
}

func (l *lazyDaemonWorkerBackend) handleReadWorkerList(ctx context.Context, params json.RawMessage) (json.RawMessage, error) {
	p, err := hostproto.DecodeWorkerListParams(params)
	if err != nil {
		return nil, err
	}
	absent, err := l.admitStoreRead(ctx)
	if err != nil {
		return nil, err
	}
	if absent {
		return marshalWorkerResult(emptyWorkerList(p.IncludeProcessDrains))
	}
	return l.dispatch(ctx, params, func(b *daemonWorkerBackend) func(context.Context, json.RawMessage) (json.RawMessage, error) {
		return b.handleWorkerList
	})
}

func (l *lazyDaemonWorkerBackend) handleReadWorkerLiveness(ctx context.Context, params json.RawMessage) (json.RawMessage, error) {
	p, err := decodeWorkerLiveness(params)
	if err != nil {
		return nil, err
	}
	absent, err := l.admitStoreRead(ctx)
	if err != nil {
		return nil, err
	}
	if absent {
		return marshalWorkerResult(hostproto.WorkerLivenessResult{ProjectRoot: p.ProjectRoot})
	}
	return l.dispatch(ctx, params, func(b *daemonWorkerBackend) func(context.Context, json.RawMessage) (json.RawMessage, error) {
		return b.handleLiveness
	})
}

// RegisterDaemonWorkerHandlers wires the worker_* handlers onto the
// "daemon" component of the registry. Returns the components registered
// (["daemon"]) for InitResponse merge.
//
// The backend is opened only when a worker request needs persistence.
// Registration itself stays store-free, including against a foreign local DB. A first-request open failure surfaces as a clear
// STORAGE_INIT_FAILED protocol error rather than a boot-time panic.
func RegisterDaemonWorkerHandlers(r *Registry, p *weftlocal.Plugin, options ...func(DaemonWorkerRegistration)) []string {
	l := &lazyDaemonWorkerBackend{plugin: p, build: func() (*daemonWorkerBackend, error) {
		return newDaemonWorkerBackend(p)
	}}
	for _, option := range options {
		if option != nil {
			option(DaemonWorkerRegistration{backend: l})
		}
	}
	r.Register(hostproto.ComponentDaemon, hostproto.MethodWorkerList, func(ctx context.Context, params json.RawMessage) (json.RawMessage, error) {
		return l.handleReadWorkerList(ctx, params)
	})
	r.Register(hostproto.ComponentDaemon, daemonproto.MethodWorkerProcessRecord, func(ctx context.Context, params json.RawMessage) (json.RawMessage, error) {
		if _, err := daemonproto.DecodeWorkerProcessRecordParams(params); err != nil {
			return nil, daemonproto.Error(daemonproto.CodeInvalidParams, "invalid process launch record")
		}
		return l.dispatchWrite(ctx, params, func(b *daemonWorkerBackend) func(context.Context, json.RawMessage) (json.RawMessage, error) {
			return b.handleProcessRecord
		})
	})
	r.Register(hostproto.ComponentDaemon, daemonproto.MethodWorkerProcessRecoveryApply, func(ctx context.Context, params json.RawMessage) (json.RawMessage, error) {
		if _, err := daemonproto.DecodeWorkerProcessRecoveryApplyParams(params); err != nil {
			return nil, daemonproto.Error(daemonproto.CodeInvalidParams, "invalid process recovery intent")
		}
		return l.dispatchWrite(ctx, params, func(b *daemonWorkerBackend) func(context.Context, json.RawMessage) (json.RawMessage, error) {
			return b.handleProcessRecoveryApply
		})
	})
	r.Register(hostproto.ComponentDaemon, daemonproto.MethodWorkerReleaseHold, func(ctx context.Context, params json.RawMessage) (json.RawMessage, error) {
		if _, err := daemonproto.DecodeWorkerReleaseHoldParams(params); err != nil {
			return nil, daemonproto.Error(daemonproto.CodeInvalidParams, "invalid process-hold release intent")
		}
		return l.dispatchWrite(ctx, params, func(b *daemonWorkerBackend) func(context.Context, json.RawMessage) (json.RawMessage, error) {
			return b.handleReleaseHold
		})
	})
	r.Register(hostproto.ComponentDaemon, daemonproto.MethodWorkspaceRecoveryDiscardHeld, func(ctx context.Context, params json.RawMessage) (json.RawMessage, error) {
		if _, err := daemonproto.DecodeWorkspaceRecoveryDiscardHeldParams(params); err != nil {
			return nil, daemonproto.Error(daemonproto.CodeInvalidParams, "invalid tmpdir recovery discard intent")
		}
		return l.dispatchWrite(ctx, params, func(b *daemonWorkerBackend) func(context.Context, json.RawMessage) (json.RawMessage, error) {
			return b.handleDiscardHeldTmpdirRecovery
		})
	})
	r.Register(hostproto.ComponentDaemon, hostproto.MethodWorkerArtifact, func(ctx context.Context, params json.RawMessage) (json.RawMessage, error) {
		if _, _, err := hostproto.DecodeWorkerArtifactParams(params); err != nil {
			return nil, err
		}
		return l.dispatchWrite(ctx, params, func(b *daemonWorkerBackend) func(context.Context, json.RawMessage) (json.RawMessage, error) {
			return b.handleArtifact
		})
	})
	r.Register(hostproto.ComponentDaemon, hostproto.MethodWorkerArtifactInspect, func(ctx context.Context, params json.RawMessage) (json.RawMessage, error) {
		p, _, err := hostproto.DecodeWorkerArtifactParams(params)
		if err != nil {
			return nil, err
		}
		if absent, err := l.admitStoreRead(ctx); err != nil {
			return nil, err
		} else if absent {
			return hostproto.MarshalResult(hostproto.WorkerArtifactInspectResult{WorkerExecutionBinding: p.WorkerExecutionBinding, Version: 1}, "worker artifact inspection")
		}
		return l.dispatch(ctx, params, func(b *daemonWorkerBackend) func(context.Context, json.RawMessage) (json.RawMessage, error) {
			return b.handleArtifactInspect
		})
	})
	r.Register(hostproto.ComponentDaemon, daemonproto.MethodWorkerRunState, func(ctx context.Context, params json.RawMessage) (json.RawMessage, error) {
		p, err := daemonproto.DecodeWorkerRunStateParams(params)
		if err != nil {
			return nil, err
		}
		pick := func(b *daemonWorkerBackend) func(context.Context, json.RawMessage) (json.RawMessage, error) {
			return b.handleRunState
		}
		if p.Operation == "apply" {
			return l.dispatchWrite(ctx, params, pick)
		}
		if absent, err := l.admitStoreRead(ctx); err != nil {
			return nil, err
		} else if absent {
			return nil, workerProtocolError(hostproto.CodeNotRegistered, "worker run state requires registration")
		}
		return l.dispatch(ctx, params, pick)
	})

	for _, method := range []string{hostproto.MethodDaemonLock, hostproto.MethodDaemonUnlock} {
		r.Register(hostproto.ComponentDaemon, method, func(ctx context.Context, params json.RawMessage) (json.RawMessage, error) {
			return l.dispatchWrite(ctx, params, func(b *daemonWorkerBackend) func(context.Context, json.RawMessage) (json.RawMessage, error) {
				if method == hostproto.MethodDaemonLock {
					return b.handleExecutionLock
				}
				return b.handleExecutionUnlock
			})
		})
	}
	r.Register(hostproto.ComponentDaemon, hostproto.MethodWorkerRegister, func(ctx context.Context, params json.RawMessage) (json.RawMessage, error) {
		if _, err := hostproto.DecodeWorkerRegisterParams(params); err != nil {
			return nil, err
		}
		return l.dispatchWrite(ctx, params, func(b *daemonWorkerBackend) func(context.Context, json.RawMessage) (json.RawMessage, error) {
			return b.handleRegister
		})
	})
	r.Register(hostproto.ComponentDaemon, hostproto.MethodWorkerHeartbeat, func(ctx context.Context, params json.RawMessage) (json.RawMessage, error) {
		return l.dispatchWrite(ctx, params, func(b *daemonWorkerBackend) func(context.Context, json.RawMessage) (json.RawMessage, error) {
			return b.handleHeartbeat
		})
	})
	r.Register(hostproto.ComponentDaemon, hostproto.MethodWorkerLiveness, func(ctx context.Context, params json.RawMessage) (json.RawMessage, error) {
		return l.handleReadWorkerLiveness(ctx, params)
	})
	r.Register(hostproto.ComponentDaemon, hostproto.MethodWorkerDeregister, func(ctx context.Context, params json.RawMessage) (json.RawMessage, error) {
		return l.dispatchWrite(ctx, params, func(b *daemonWorkerBackend) func(context.Context, json.RawMessage) (json.RawMessage, error) {
			return b.handleDeregister
		})
	})
	r.Register(hostproto.ComponentDaemon, hostproto.MethodWorkerResolveRunBinding, func(ctx context.Context, params json.RawMessage) (json.RawMessage, error) {
		if _, err := hostproto.DecodeWorkerResolveRunBindingParamsForRecovery(params); err != nil {
			return nil, err
		}
		if absent, err := l.admitStoreRead(ctx); err != nil {
			return nil, err
		} else if absent {
			return nil, workerProtocolError(hostproto.CodeNotRegistered, "saved run binding requires registration")
		}
		return l.dispatch(ctx, params, func(b *daemonWorkerBackend) func(context.Context, json.RawMessage) (json.RawMessage, error) {
			return b.handleResolveRunBinding
		})
	})
	r.Register(hostproto.ComponentDaemon, daemonproto.MethodWorkerLease, func(ctx context.Context, params json.RawMessage) (json.RawMessage, error) {
		if _, err := daemonproto.DecodeWorkerLeaseParamsForRecovery(params); err != nil {
			return nil, err
		}
		return l.dispatchWrite(ctx, params, func(b *daemonWorkerBackend) func(context.Context, json.RawMessage) (json.RawMessage, error) {
			return b.handleLease
		})
	})
	r.Register(hostproto.ComponentDaemon, daemonproto.MethodWorkerDecline, func(ctx context.Context, params json.RawMessage) (json.RawMessage, error) {
		if _, err := daemonproto.DecodeWorkerDeclineParams(params); err != nil {
			return nil, err
		}
		return l.dispatchWrite(ctx, params, func(b *daemonWorkerBackend) func(context.Context, json.RawMessage) (json.RawMessage, error) {
			return b.handleDecline
		})
	})
	r.Register(hostproto.ComponentDaemon, daemonproto.MethodWorkerHoldWorkspaceRecovery, func(ctx context.Context, params json.RawMessage) (json.RawMessage, error) {
		p, err := daemonproto.DecodeWorkerHoldWorkspaceRecoveryParams(params)
		if err != nil {
			return nil, err
		}
		return l.dispatch(ctx, params, func(b *daemonWorkerBackend) func(context.Context, json.RawMessage) (json.RawMessage, error) {
			return func(ctx context.Context, _ json.RawMessage) (json.RawMessage, error) {
				return b.handleHoldWorkspaceRecovery(ctx, p)
			}
		})
	})
	r.Register(hostproto.ComponentDaemon, daemonproto.MethodWorkerRenew, func(ctx context.Context, params json.RawMessage) (json.RawMessage, error) {
		if _, err := daemonproto.DecodeWorkerRenewParams(params); err != nil {
			return nil, err
		}
		return l.dispatchWrite(ctx, params, func(b *daemonWorkerBackend) func(context.Context, json.RawMessage) (json.RawMessage, error) {
			return b.handleRenew
		})
	})
	r.Register(hostproto.ComponentDaemon, hostproto.MethodWorkerAck, func(ctx context.Context, params json.RawMessage) (json.RawMessage, error) {
		if _, err := hostproto.DecodeWorkerAckParams(params); err != nil {
			return nil, err
		}
		return l.dispatchWrite(ctx, params, func(b *daemonWorkerBackend) func(context.Context, json.RawMessage) (json.RawMessage, error) {
			return b.handleAck
		})
	})
	r.Register(hostproto.ComponentDaemon, daemonproto.MethodWorkerWorkflowState, func(ctx context.Context, params json.RawMessage) (json.RawMessage, error) {
		if _, err := hostproto.DecodeWorkerWorkflowStateParams(params); err != nil {
			return nil, err
		}
		return l.dispatchWrite(ctx, params, func(b *daemonWorkerBackend) func(context.Context, json.RawMessage) (json.RawMessage, error) {
			return b.handleWorkflowState
		})
	})
	r.Register(hostproto.ComponentDaemon, hostproto.MethodWorkerProgress, func(ctx context.Context, params json.RawMessage) (json.RawMessage, error) {
		if _, err := hostproto.DecodeWorkerProgressParams(params); err != nil {
			return nil, err
		}
		return l.dispatchWrite(ctx, params, func(b *daemonWorkerBackend) func(context.Context, json.RawMessage) (json.RawMessage, error) {
			return b.handleProgress
		})
	})
	r.Register(hostproto.ComponentDaemon, hostproto.MethodWorkerOutput, func(ctx context.Context, params json.RawMessage) (json.RawMessage, error) {
		if _, err := hostproto.DecodeWorkerOutputParams(params); err != nil {
			return nil, err
		}
		return l.dispatchWrite(ctx, params, func(b *daemonWorkerBackend) func(context.Context, json.RawMessage) (json.RawMessage, error) {
			return b.handleOutput
		})
	})
	r.Register(hostproto.ComponentDaemon, daemonproto.MethodWorkerComplete, func(ctx context.Context, params json.RawMessage) (json.RawMessage, error) {
		if _, err := daemonproto.DecodeWorkerCompleteParams(params); err != nil {
			return nil, err
		}
		return l.dispatchWrite(ctx, params, func(b *daemonWorkerBackend) func(context.Context, json.RawMessage) (json.RawMessage, error) {
			return b.handleComplete
		})
	})
	r.Register(hostproto.ComponentDaemon, daemonproto.MethodWorkerFail, func(ctx context.Context, params json.RawMessage) (json.RawMessage, error) {
		if _, err := daemonproto.DecodeWorkerFailParams(params); err != nil {
			return nil, err
		}
		return l.dispatchWrite(ctx, params, func(b *daemonWorkerBackend) func(context.Context, json.RawMessage) (json.RawMessage, error) {
			return b.handleFail
		})
	})
	r.Register(hostproto.ComponentDaemon, daemonproto.MethodWorkerEscalate, func(ctx context.Context, params json.RawMessage) (json.RawMessage, error) {
		if _, err := daemonproto.DecodeWorkerEscalateParams(params); err != nil {
			return nil, err
		}
		return l.dispatchWrite(ctx, params, func(b *daemonWorkerBackend) func(context.Context, json.RawMessage) (json.RawMessage, error) {
			return b.handleEscalate
		})
	})
	r.Register(hostproto.ComponentDaemon, hostproto.MethodWorkerGateEvaluation, func(ctx context.Context, params json.RawMessage) (json.RawMessage, error) {
		if _, err := hostproto.DecodeWorkerGateEvaluationParams(params); err != nil {
			return nil, err
		}
		return l.dispatchWrite(ctx, params, func(b *daemonWorkerBackend) func(context.Context, json.RawMessage) (json.RawMessage, error) {
			return b.handleGateEvaluation
		})
	})

	r.Register(hostproto.ComponentDaemon, daemonproto.MethodWorkerLeaseLost, func(ctx context.Context, params json.RawMessage) (json.RawMessage, error) {
		if _, err := daemonproto.DecodeWorkerLeaseLostParams(params); err != nil {
			return nil, err
		}
		return l.dispatchWrite(ctx, params, func(b *daemonWorkerBackend) func(context.Context, json.RawMessage) (json.RawMessage, error) {
			return b.handleLeaseLost
		})
	})
	return []string{hostproto.ComponentDaemon}
}

// handleHeartbeat answers the worker heartbeat and refreshes this project's
// liveness pulse. The host client sends NO params
// (internal/cli/daemon_worker_plugin_backend.go Heartbeat), so the project root
// and worker id come from the request's immutable binding capture.
//
// A failed pulse write must NOT fail the heartbeat RPC: the worker loop would
// treat a heartbeat error as a dead registration and re-register in a loop.
// The error is logged at warn and the response is still OK. The stale pulse it
// leaves behind fails CLOSED for dispatch (an old or absent pulse reads as an
// absent consumer), and core/worker/loop.go's heartbeat loop logs-and-continues
// on a Heartbeat error anyway.
func (b *daemonWorkerBackend) handleHeartbeat(ctx context.Context, _ json.RawMessage) (json.RawMessage, error) {
	ctx, done := b.beginWorkerRequest(ctx)
	defer done()
	b.pulseIfRegistered(ctx)

	losses, err := b.heartbeatLosses(ctx)
	if err != nil {
		return nil, workerProtocolError("INTERNAL", "cannot evaluate held leases")
	}
	resp := coreworker.HeartbeatResponse{OK: true, ServerTime: time.Now().UTC(), LostLeases: losses}
	return marshalWorkerResult(resp)
}

// handleOutput persists the in-progress executor output tail as a progress log
// note. Local mode has no separate output sink, so an append-only progress
// entry preserves operator visibility without a new table. The host
// OutputReporter calls this opportunistically; failures must not brick the run,
// so a "no active claim" log error is tolerated as idempotent.
func (b *daemonWorkerBackend) handleOutput(ctx context.Context, params json.RawMessage) (json.RawMessage, error) {
	ctx, done := b.beginWorkerRequest(ctx)
	defer done()
	fixed := b.requestBinding(ctx)
	p, err := hostproto.DecodeWorkerOutputParams(params)
	if err != nil {
		return nil, err
	}
	if ctx.Value(workerMutationKey{}) == nil {
		return b.mutateExecution(ctx, params, "output", (*daemonWorkerBackend).handleOutput)
	}

	var bindingErr error
	var taskID string
	ctx, taskID, bindingErr = b.executionTokenContext(ctx, p.WorkerExecutionBinding, p.LeaseToken)
	if bindingErr != nil {
		return nil, bindingErr
	}
	if p.Output == "" {
		return nil, nil
	}
	note := "executor output: " + p.Output
	if len(p.Output) > maxWorkerOutputNoteBytes {
		originalLen := len(p.Output)
		cut := originalLen - maxWorkerOutputNoteBytes
		limit := cut + utf8.UTFMax
		if limit > originalLen {
			limit = originalLen
		}
		for cut < limit && !utf8.RuneStart(p.Output[cut]) {
			cut++
		}
		kept := p.Output[cut:]
		note = fmt.Sprintf("executor output (truncated, showing last %d of %d bytes): %s", len(kept), originalLen, kept)
	}
	if err := fixed.reporter.Progress(ctx, taskID, 0, note); err != nil {
		// Output flushes are opportunistic and may race the terminal
		// transition: LogProgress admits owned tasks in claimed, needs_design,
		// design_ready, ready_for_implementation, and in_progress. A late flush
		// arriving after the task leaves that window makes LogProgress reject with
		// model.ErrInvalid ("cannot log progress on task in status ..."). That
		// is a benign no-op for output, not a worker failure. ErrLeaseNotFound/
		// ErrLeaseExpired are the queue-side equivalents.
		if isWorkerTerminalNoop(err) || errors.Is(err, model.ErrInvalid) {
			return nil, nil
		}
		return nil, workerOwnershipError(ctx, err, taskID)
	}
	return nil, nil
}

// terminalCommitGrace bounds how long a detached terminal commit may run. A
// terminal report that has been RECEIVED must be committed (the task-side write
// AND the queue-row release), but a store that hangs must not pin the handler
// forever, so the detachment is time-bounded rather than open-ended.
const terminalCommitGrace = 5 * time.Second

// detachedTerminalContext returns a context for committing a terminal worker
// report (worker_complete / worker_fail / worker_escalate) after the RPC that
// carried it has already been received. It deliberately drops the caller's
// cancellation with context.WithoutCancel: the worker has already decided the
// outcome, and running the commit on the request ctx means a cancelling caller
// silently leaves the task_queue row 'leased' forever while the task side may
// have transitioned (or, worse, loses the escalation row) — undoing the
// escalation lease-release fix. The timeout is bounded so a wedged store cannot
// pin the handler indefinitely; a commit that times out FAILS CLOSED — the row
// is never left leasable, because the pause commits the task's status and its
// queue row's terminal transition in one transaction, and the lease store
// refuses a row whose task is no longer in a work state. Expiry alone is NOT a
// remedy: an expired row is re-leasable, not terminal.
//
// Values carried on ctx are preserved: WithoutCancel removes only cancellation,
// not the request's identity/routing values. Same shape as core/worker's
// cleanupCheckpoint (loop_resume.go).
func detachedTerminalContext(ctx context.Context) (context.Context, context.CancelFunc) {
	return detachedRequestTimeout(ctx, terminalCommitGrace)
}

// workerProtocolError, decodeWorkerParams, and marshalWorkerResult are thin
// package-local delegators to the shared daemonproto contract helpers. They
// exist (rather than per-call-site daemonproto invocations) because every
// daemon bridge in this package uses them at dozens of call sites with the
// same "worker" message prefix; the single implementation lives in
// internal/daemon/daemonproto.
func workerProtocolError(code, message string) error {
	return daemonproto.Error(code, message)
}

func workerStorageInitError(err error) error {
	if timeout := storeinit.ProjectStoreLockTimeoutProtocolError(err, hostproto.CodeStorageInitFailed); timeout != nil {
		return timeout
	}
	return workerProtocolError(hostproto.CodeStorageInitFailed, err.Error())
}

func decodeWorkerParams(params json.RawMessage, out any) error {
	return hostproto.DecodeParams(params, out, "worker")
}

func marshalWorkerResult(v any) (json.RawMessage, error) {
	return hostproto.MarshalResult(v, "worker")
}

// --- updater/escalation adapters (mirror internal/cli) ---

type workerUpdater struct {
	pending  *storage.PendingEscalation
	taskSvc  *service.TaskService
	workerID string
}

func (u *workerUpdater) LogProgress(ctx context.Context, taskID string, percentage int, notes string) error {
	_, err := u.taskSvc.LogProgress(ctx, taskID, u.workerID, percentage, notes)
	return err
}

func (u *workerUpdater) CompleteTask(ctx context.Context, taskID string, summary string) error {
	_, err := u.taskSvc.Complete(ctx, taskID, u.workerID, summary)
	return err
}

func (u *workerUpdater) FailTask(ctx context.Context, taskID string, reason string) error {
	_, err := u.taskSvc.FailTask(ctx, taskID, service.TaskClaimClearIntent{Reason: reason, Force: true, ChangedBy: u.workerID})
	return err
}

func (u *workerUpdater) PauseTask(ctx context.Context, taskID string) error {
	if u.pending != nil {
		_, err := u.taskSvc.PauseTaskWithEscalation(ctx, taskID, service.TaskPauseEscalationCommand{Reason: "worker escalated local queue task", Pending: u.pending, Force: true, ChangedBy: u.workerID})
		return err
	}
	_, err := u.taskSvc.PauseTask(ctx, taskID, service.TaskPauseCommand{Reason: "worker escalated local queue task", Force: true, ChangedBy: u.workerID})
	return err
}

// workerEscalationCreator lazily opens the daemon escalation store
// (.weft/daemon.db) on first use. The store is a sibling of the main SDLC DB
// (.weft/sdlc.db) and is created on demand so plugin processes that never
// escalate (the common
// case) — and processes booted without a project root — pay no boot cost and
// hit no open-failure boot hazard.
type workerEscalationCreator struct {
	deliveryOutbox   storage.EscalationOutboxStore
	transactionStore storage.Store
	deliveryError    *error
	outbox           storage.EscalationOutboxStore
	pending          *storage.PendingEscalation
	root             string
	mu               sync.Mutex
	store            *daemonesc.Store
	closeHandle      func(*daemonesc.Store) error
}

// ensureStoreLocked returns the cached store, opening it on first use. The
// caller holds c.mu for the whole ensure-and-write so retirement cannot close
// this fixed-root dependency mid-write.
func (c *workerEscalationCreator) ensureStoreLocked(ctx context.Context) (*daemonesc.Store, error) {
	if c.store != nil {
		return c.store, nil
	}
	if c.root == "" {
		return nil, errors.New("worker escalation requires a project root (.weft/daemon.db); none configured")
	}
	dir := filepath.Join(c.root, ".weft")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, fmt.Errorf("create escalation store dir: %w", err)
	}
	store, err := daemonesc.OpenInbox(ctx, filepath.Join(dir, "daemon.db"), true)
	if err != nil {
		return nil, fmt.Errorf("open escalation store: %w", err)
	}
	c.store = store
	return store, nil
}

// close retires only the cached handle of this fixed-root dependency after
// replacement publication. It shares the write lock with CreateEscalation and
// never changes the root or opens storage. Registration logs cleanup errors.
func (c *workerEscalationCreator) close() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.store == nil {
		return nil
	}
	var err error
	if c.closeHandle != nil {
		err = c.closeHandle(c.store)
	} else {
		err = c.store.Close()
	}
	c.store = nil
	return err
}

func (c *workerEscalationCreator) CreateEscalation(ctx context.Context, taskID string, question string, options []string, executorName string, metadata map[string]string, contextSummary string, worktreePath string) error {
	if c.pending != nil {
		if taskID != c.pending.TaskID || metadata[workerPauseIDKey] != c.pending.PauseID {
			return fmt.Errorf("worker escalation delivery identity mismatch")
		}
		if store := c.transactionStore; store != nil && sqlite.AfterCommit(store, func() {
			delivery, cancel := detachedRequest(ctx)
			defer cancel()
			if err := deliverWorkerEscalation(delivery, c.outbox, *c.pending); err != nil {
				logEscalationRecoveryFailure(*c.pending, err)
				if c.deliveryError != nil {
					*c.deliveryError = err
				}
			}
		}) {
			return nil
		}
		return deliverWorkerEscalation(ctx, c.outbox, *c.pending)
	}
	// Hold c.mu across ensure-and-write so retirement cannot close this handle
	// during a write. This dependency's root never changes.
	ctx, cancel := daemonesc.WithInboxBudget(ctx)
	defer cancel()
	if err := daemonesc.AcquireInboxLock(ctx, &c.mu); err != nil {
		return err
	}
	defer c.mu.Unlock()
	store, err := c.ensureStoreLocked(ctx)
	if err != nil {
		return err
	}
	_, err = store.CreateEscalation(ctx, &daemonesc.Escalation{
		TaskID:         taskID,
		Question:       question,
		Options:        options,
		Metadata:       metadata,
		ExecutorName:   executorName,
		ContextSummary: contextSummary,
		WorktreePath:   worktreePath,
	})
	return err
}

// handleWorkerList reads held acquisitions even when their worker is no longer
// registered. It never repairs a malformed row or fabricates correlation.
func emptyWorkerList(includeProcessDrains bool) hostproto.WorkerListResult {
	result := hostproto.WorkerListResult{Workers: []hostproto.WorkerListItem{}}
	if includeProcessDrains {
		now := time.Now().UTC()
		result.ObservedAt = &now
	}
	return result
}

func (b *daemonWorkerBackend) handleWorkerList(ctx context.Context, raw json.RawMessage) (json.RawMessage, error) {
	p, err := hostproto.DecodeWorkerListParams(raw)
	if err != nil {
		return nil, err
	}
	if p.IncludeProcessDrains && !b.processDrainDeclared {
		return nil, daemonproto.ErrorWithKind("NOT_FOUND", "process-drain listing unavailable", daemonproto.ErrorKindMethodNotFound)
	}
	result := emptyWorkerList(p.IncludeProcessDrains)
	if !p.IncludeProcessDrains {
		return marshalWorkerResult(result)
	}
	indices := map[string]int{}
	ensure := func(worker string) int {
		if i, ok := indices[worker]; ok {
			return i
		}
		i := len(result.Workers)
		indices[worker] = i
		result.Workers = append(result.Workers, hostproto.WorkerListItem{WorkerID: worker, Source: "local", ProcessDrainMode: "hold_v1"})
		return i
	}
	ctx, done := b.beginWorkerRequest(ctx)
	defer done()
	fixed := b.requestBinding(ctx)
	if b.isRegistered() {
		ensure(fixed.workerID)
	}
	err = storage.ReadTx(ctx, b.store, func(tx storage.Store) error {
		reader, ok := tx.(storage.ProcessHoldReader)
		if !ok {
			return errors.New("hold reader unavailable")
		}
		holds, err := reader.ListProcessHolds(ctx)
		if err != nil {
			return err
		}
		for _, h := range holds {
			if h.CapacityState != "held" {
				continue
			}
			observed := h.HeldAt
			if h.ObservedAt != nil {
				observed = *h.ObservedAt
			}
			correlation := "unavailable"
			if h.ExecutionID != "" {
				correlation = "available"
			}
			status := daemonproto.WorkerProcessDrainStatus{Provider: h.Provider, TaskID: h.TaskID, RunID: h.RunID, ExecutionID: h.ExecutionID, ExecutionCorrelation: correlation, HoldID: h.ID, HoldRevision: h.Revision, LeaseID: coreworker.LeaseID(h.Lease), State: "held_unknown", ObservedAt: observed, HeldAt: &h.HeldAt, Drain: &h.Drain}
			if p.IncludeProcessRecovery {
				status.Recovery, status.PendingCensusID = h.Recovery, h.PendingCensusID
			}
			encoded, err := json.Marshal(status)
			if err != nil {
				return err
			}
			if _, err = daemonproto.DecodeWorkerProcessDrainStatus(encoded); err != nil {
				return err
			}
			i := ensure(h.WorkerID)
			result.Workers[i].ProcessDrains = append(result.Workers[i].ProcessDrains, status)
		}
		return nil
	})
	if err != nil {
		return nil, daemonproto.Error(hostproto.CodeInternal, "process-drain inventory unavailable")
	}
	return marshalWorkerResult(result)
}
