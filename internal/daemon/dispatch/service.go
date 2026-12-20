package dispatch

import (
	"context"
	"encoding/json"
	"fmt"
	"time"
	coreexecutor "wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/worker"

	"wefthq.dev/weft/internal/daemon/dispatch/admissionstore"
	"wefthq.dev/weft/internal/daemon/escalation"
	"wefthq.dev/weft/internal/executor"
	"wefthq.dev/weft/internal/process"
	"wefthq.dev/weft/internal/taskevents"
	"wefthq.dev/weft/internal/worker/consumerliveness"
)

// TaskWorkflowValidator checks a resolved name and its original YAML with storage.
type TaskWorkflowValidator func(context.Context, string, string) error

// Deps contains composition-provided collaborators. Service does not discover
// providers or reinterpret their task policy.
type Deps struct {
	ValidateTaskWorkflow TaskWorkflowValidator
	// DecisionContext and DecisionSettlement are explicit inactive owner ports.
	DecisionContext      daemonproto.OutsideDecisionBackend
	DecisionSettlement   func(context.Context) (daemonproto.DispatchSettlementBackend, error)
	GateContextValidator worker.GateContextValidator
	// PreparationTimeout overrides the total preparation budget; nonpositive uses the default.
	PreparationTimeout time.Duration
	// ReadinessProbeTimeout overrides the engine-auth preflight bound; nonpositive
	// uses DefaultReadinessProbeTimeout from internal/executor.
	ReadinessProbeTimeout time.Duration
	Adhoc                 *AdhocDeps
	// AdmissionJournal overrides the lazy project-root daemon journal.
	AdmissionJournal *admissionstore.Store
	// AdmissionScope names the pinned daemon owner; queue namespace is added by Service.
	AdmissionScope string
	// ValidateBindings preserves the live owner restart latch before identity lookup.
	ValidateBindings func(string) error
	// MintRunID and Now are zero-argument admission entropy and UTC-clock seams.
	MintRunID                  func() string
	Now                        func() time.Time
	Hydration                  *DispatchDeps
	Enqueuer, LocalEnqueuer    TaskEnqueuer
	TaskCreator                TaskCreator
	PrerequisitePolicy         PrerequisitePolicyFunc
	WorkSessionBeginner        WorkSessionBeginner
	WorkspaceUploader          WorkspaceUploader
	ProcessResolver            *process.ProcessResolver
	WorkflowStartStateResolver WorkflowStartStateResolver
	EscalationProvider         escalation.EscalationProvider
	EventSubscriber            taskevents.Subscriber
	Registry                   *executor.ExecutorRegistry
	ModelCatalog               func(context.Context) ([]string, error)
	ConsumerLiveness           consumerliveness.Client
	Liveness                   consumerliveness.Policy
	// Placements resolves explicitly requested named placements; nil admits none.
	Placements NamedPlacements
	// SourceRevision resolves the current commit of a canonical project root for a fresh named admission.
	SourceRevision func(ctx context.Context, root string) (string, error)
	ProjectRoot    string
	ConfigSource   ConfigSource
	BootConfig     ConfigSnapshot
}

// Service owns host daemon dispatch preparation and submission. Its dependencies
// are fixed at construction; each prepared attempt owns its own mutable state.
type Service struct {
	deps Deps
	// effectBackoff replaces the pause between contended occurrence-effect
	// attempts in tests that place the cleanup grace's expiry; nil is the
	// production timer.
	effectBackoff            func(context.Context) bool
	preparationTimeout       func(context.Context, time.Duration) (context.Context, context.CancelFunc)
	reconcileTimeout         func(context.Context, time.Duration) (context.Context, context.CancelFunc)
	selectionCleanupDeadline func(context.Context, time.Time) (context.Context, context.CancelFunc)
}

func NewService(deps Deps) *Service {
	if deps.Adhoc != nil {
		copy := *deps.Adhoc
		if copy.LeaseTiming != nil {
			timing := *copy.LeaseTiming
			copy.LeaseTiming = &timing
		}
		copy.GateNames = append([]string(nil), copy.GateNames...)
		deps.Adhoc = &copy
	}
	return &Service{
		deps:                     deps,
		preparationTimeout:       context.WithTimeout,
		reconcileTimeout:         context.WithTimeout,
		selectionCleanupDeadline: context.WithDeadline,
	}
}

// ConfigSnapshot is the immutable per-attempt executor preference, settings,
// permission and timeout view.
type ConfigSnapshot struct {
	DefaultExecutor     string                                 `json:",omitempty"`
	ExecutorDefaults    coreexecutor.ExecutionSettingsSnapshot `json:",omitempty"`
	AllowCrossDirectory bool
	ExecutionTimeout    time.Duration
}

// ConfigSource supplies the settings for the next attempt, or refuses it.
type ConfigSource func() (ConfigSnapshot, error)

// Legacy taskless composition has no daemon binding dependency.
func (s *Service) checkExecutionBinding() error {
	if s.deps.Adhoc == nil || s.deps.Adhoc.ExecutionSettingsVersion == 0 {
		return nil
	}
	return s.checkAdmissionBinding()
}

// SnapshotConfig reads once before preparation, refusing an unreadable source.
func (s *Service) SnapshotConfig() (ConfigSnapshot, error) {
	if err := s.checkExecutionBinding(); err != nil {
		return ConfigSnapshot{}, err
	}
	if s.deps.ConfigSource == nil {
		snapshot := s.deps.BootConfig
		snapshot.ExecutorDefaults = snapshot.ExecutorDefaults.Clone()
		return snapshot, nil
	}
	snapshot, err := s.deps.ConfigSource()
	if err != nil {
		return ConfigSnapshot{}, fmt.Errorf("cannot evaluate daemon.yaml for this dispatch (refusing rather than falling back to a permissive default): %w", err)
	}
	snapshot.ExecutorDefaults = snapshot.ExecutorDefaults.Clone()
	return snapshot, nil
}

const DefaultExecutionTimeout = 30 * time.Minute

func ExecutionTimeoutContractStringFor(timeout time.Duration) string {
	if timeout <= 0 {
		timeout = DefaultExecutionTimeout
	}
	return timeout.String()
}

// EnqueueInput contains decoded surface parameters; provider options stay opaque.
type EnqueueInput struct {
	SchedulerOrigin *daemonproto.SchedulerDispatchOrigin `json:",omitempty"`
	// AdmissionKey is a producer operation key; empty requests a generated key.
	AdmissionKey    string
	TaskID          string
	Prompt          string
	Executor        string
	Model           string
	Root            string
	Workflow        string
	TargetRoot      string
	Target          string
	ProjectID       string
	Force           bool
	ExecutorOptions map[string]string `json:",omitempty"`
	ProviderOptions map[string]string
}
type RedispatchInput struct{ TaskID, Model, Executor, AdmissionKey string }

func cloneOptions(options map[string]string) map[string]string {
	if options == nil {
		return nil
	}
	result := make(map[string]string, len(options))
	for k, v := range options {
		result[k] = v
	}
	return result
}

// MarshalJSON retains legacy admission digests when no new settings are used.
func (c ConfigSnapshot) MarshalJSON() ([]byte, error) {
	type legacy struct {
		AllowCrossDirectory bool
		ExecutionTimeout    time.Duration
	}
	if c.ExecutorDefaults == nil && c.DefaultExecutor == "" {
		return json.Marshal(legacy{c.AllowCrossDirectory, c.ExecutionTimeout})
	}
	type plain ConfigSnapshot
	return json.Marshal(plain(c))
}

// timeoutFallback is the daemon-level fallback shared by every projection.
func (c ConfigSnapshot) timeoutFallback() time.Duration {
	if c.ExecutionTimeout <= 0 {
		return DefaultExecutionTimeout
	}
	return c.ExecutionTimeout
}

// executorExecutionTimeout projects the legacy executor/daemon tier. run is the
// optional per-run override. It returns the effective timeout (run wins), the
// baseline scalar without the run override, and the tier that won; the
// precedence order itself lives only in the core owner.
func (c ConfigSnapshot) executorExecutionTimeout(run *time.Duration, engine string) (effective, baseline time.Duration, source coreexecutor.TimeoutSource) {
	executorOverride := c.ExecutorDefaults[engine].ExecutionTimeout
	baseline, _ = coreexecutor.ResolveExecutionTimeout(nil, nil, executorOverride, c.timeoutFallback())
	effective, source = coreexecutor.ResolveExecutionTimeout(run, nil, executorOverride, c.timeoutFallback())
	return effective, baseline, source
}
