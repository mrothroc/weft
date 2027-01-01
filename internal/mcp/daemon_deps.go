package mcp

import (
	"context"
	"sync"
	"time"
	"wefthq.dev/weft/core/worker"

	"wefthq.dev/weft/internal/daemon/dispatch"
	"wefthq.dev/weft/internal/daemon/environmentreport"
	"wefthq.dev/weft/internal/daemon/escalation"
	"wefthq.dev/weft/internal/executor"
	"wefthq.dev/weft/internal/process"
	"wefthq.dev/weft/internal/provenance"
	"wefthq.dev/weft/internal/taskevents"
	"wefthq.dev/weft/internal/worker/consumerliveness"
	"wefthq.dev/weft/internal/worker/runtimepath"
)

func NewLocalEnqueuer(registry *executor.ExecutorRegistry, backend LocalQueueEnqueuer) *LocalEnqueuer {
	return dispatch.NewLocalEnqueuer(registry, backend)
}

type runtimePoolDeps struct {
	registry *executor.ExecutorRegistry
}

// DaemonToolDeps is the explicit wiring surface for DaemonTool collaborators.
// Sparse values preserve NewDaemonTool defaults; pointer fields distinguish
// "not provided" from an intentional zero value.
type DaemonToolDeps struct {
	ValidateTaskWorkflow dispatch.TaskWorkflowValidator
	Placements           dispatch.NamedPlacements
	SourceRevision       func(context.Context, string) (string, error)
	GateContextValidator worker.GateContextValidator
	Adhoc                *dispatch.AdhocDeps
	// ValidateBindings refuses stale boot-time collaborators before each call.
	ValidateBindings func(string) error
	// AdmissionScope names the boot-pinned daemon owner for durable run identity.
	AdmissionScope      string
	TaskCreator         TaskCreator
	DefaultWorkflow     string
	EventSubscriber     taskevents.Subscriber
	DesktopNotifier     *desktopNotifier
	AllowCrossDirectory *bool
	ProvenanceReporter  provenance.ProvenanceReporter
	WorkerLister        WorkerLister
	QueueAdmin          QueueAdmin
	QueueReadHint       string
	EscalationProvider  escalation.EscalationProvider
	PendingEscalations  *escalation.PendingReader
	EnvironmentProblems *environmentreport.Reader
	ModelLister         AvailableModelLister
	PatchDownloader     PatchDownloader

	StatusQuerier     TaskStatusQuerier
	DispatchDeps      *DispatchDeps
	WorkspaceUploader WorkspaceUploader
	Enqueuer          TaskEnqueuer
	LocalEnqueuer     TaskEnqueuer
	ConsumerLiveness  consumerliveness.Client
	ProjectRoot       string
	// RuntimeInputs is the invocation-captured worker runtime pool. The local
	// worker roster and log tailer read the registry through it so no other
	// consumer re-reads WEFT_RUNTIME_DIR ambiently.
	RuntimeInputs runtimepath.Inputs
	// ConsumerLivenessPolicy is the staleness threshold + clock the worker_liveness
	// read and the redispatch gate share. The zero value is the production policy,
	// so a caller that injects nothing gets today's behavior.
	ConsumerLivenessPolicy consumerliveness.Policy
	ProcessResolver        *process.ProcessResolver
	ModelValidator         ModelValidator
	MetricsQuerier         MetricsQuerier
	CostsQuerier           CostsQuerier
	// DaemonInvoke is the host->daemon component routing seam used by the
	// host-owned engines scorecard tool. Wired whenever a daemon provider is
	// active (local or remote).
	DaemonInvoke        DaemonInvoke
	WorkSessionBeginner WorkSessionBeginner
	PrerequisitePolicy  PrerequisitePolicyFunc

	// WorkflowStartStateResolver asks the active plugin where a dispatched
	// workflow should start (ADR 0015). It is OPTIONAL with a safe zero: nil
	// means "this host cannot ask", which is distinct from a plugin answering
	// method_not_found. The daemon dispatch paths consume it: enqueue and
	// redispatch both resolve their start state through applyPluginStartState,
	// which asks this resolver. Wiring lives in internal/app/app_executors.go.
	WorkflowStartStateResolver WorkflowStartStateResolver

	// ExecutionTimeout is the per-attempt cap applied to a single engine
	// execution, carried on the enqueue/redispatch contract as
	// execution_timeout. It is the lease-contract limit enforced by
	// core/executor, NOT the daemon's session_timeout. Zero means "unset"; the
	// tool substitutes its documented default so a Go-literal zero can never
	// silently remove the cap.
	//
	// This is the BOOT-VALUE FALLBACK, used only when DispatchConfigSource is
	// nil. With a source wired, each dispatch takes a fresh snapshot and this
	// field is never consulted.
	ExecutionTimeout time.Duration

	// DispatchConfigSource re-reads the daemon settings that bound ONE dispatch
	// (the cross-directory permission and the execution timeout) at the start of
	// every enqueue/redispatch call. It exists so an edited daemon.yaml takes
	// effect on the next dispatch without a restart, and it takes a SNAPSHOT so
	// an in-flight dispatch never observes a mid-run change and concurrent
	// dispatches never share mutable config.
	//
	// nil means "no re-read": the tool uses the boot values (AllowCrossDirectory,
	// ExecutionTimeout) exactly as before this source existed. A non-nil error
	// REFUSES the dispatch — inability to evaluate is not a pass — rather than
	// falling back to the permissive default. Wiring lives in
	// internal/app/app_executors.go and re-reads through daemon.LoadConfig (the
	// same reader the desktop notifier uses; there is no second config parser).
	DispatchConfigSource DispatchConfigSource
}

type DispatchConfigSnapshot = dispatch.ConfigSnapshot
type DispatchConfigSource = dispatch.ConfigSource

type dispatchState struct {
	placements                 dispatch.NamedPlacements
	sourceRevision             func(context.Context, string) (string, error)
	validateTaskWorkflow       dispatch.TaskWorkflowValidator
	gateContextValidator       worker.GateContextValidator
	adhoc                      *dispatch.AdhocDeps
	admissionScope             string
	hydration                  *DispatchDeps
	enqueuer                   TaskEnqueuer
	localEnqueuer              TaskEnqueuer
	consumerLiveness           consumerliveness.Client
	liveness                   consumerliveness.Policy
	modelValidator             ModelValidator
	modelLister                AvailableModelLister
	workspaceUploader          WorkspaceUploader
	taskCreator                TaskCreator
	processResolver            *process.ProcessResolver
	workflowStartStateResolver WorkflowStartStateResolver
	defaultWorkflow            string
	projectRoot                string
	allowCrossDirectory        bool
	executionTimeout           time.Duration
	dispatchConfigSource       DispatchConfigSource
}

type remoteQueueDeps struct {
	workerLister  WorkerLister
	queueAdmin    QueueAdmin
	queueReadHint string
	statusQuerier TaskStatusQuerier

	// workerLaneSnapshotter is lazily built from workerLister on first access
	// (see DaemonTool.WorkerLaneSnapshotter) so its TTL cache is shared across
	// tool calls.
	workerLaneOnce        sync.Once
	workerLaneSnapshotter *WorkerLaneSnapshotter
}

type resultDeps struct {
	patchDownloader PatchDownloader
}

type observabilityDeps struct {
	metricsQuerier MetricsQuerier
	costsQuerier   CostsQuerier

	eventSubscriber    taskevents.Subscriber
	desktopNotifier    *desktopNotifier
	escalationProvider escalation.EscalationProvider
}

type provenanceDeps struct {
	// Persistent work-session collaborator + dispatch-time prerequisite
	// policy. Both nil-safe — when unwired the
	// daemon retains its original behavior so existing tests continue to pass
	// untouched. Wiring lives in internal/app/app_executors.go (host).
	workSessionBeginner WorkSessionBeginner
	prerequisitePolicy  PrerequisitePolicyFunc
}
