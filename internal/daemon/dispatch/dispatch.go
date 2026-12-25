package dispatch

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"sync"
	"time"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/process"
	"wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/internal/adhocstate"
	"wefthq.dev/weft/internal/config"
	"wefthq.dev/weft/internal/daemon/adhoclease"
	"wefthq.dev/weft/internal/daemon/dispatch/admissionstore"
	"wefthq.dev/weft/internal/daemon/maintenance"
	"wefthq.dev/weft/internal/daemon/placement"
	"wefthq.dev/weft/internal/daemon/runstate"
	"wefthq.dev/weft/internal/daemon/taskcoord"
	iexecutor "wefthq.dev/weft/internal/executor"
	"wefthq.dev/weft/internal/executor/cliexec"
	"wefthq.dev/weft/internal/redaction"
	"wefthq.dev/weft/internal/worker/runtimepath"
)

// DispatchInput selects the same dispatch use case's placement. Ad hoc prompts
// are opaque execution input and never create a task.
type DispatchInput struct {
	// Foreground hands final publication to the CLI renderer. It never changes admission identity.
	Foreground bool `json:"-"`
	EnqueueInput
	Placement      string
	StageRange     *worker.WorkflowRange `json:",omitempty"`
	ImageSelection string                `json:",omitempty"`
	// RunTimeout is the wall-clock budget for one ad hoc execution. Nil derives
	// one from the selected gate limits. It is host-only, never enqueued to a pool provider.
	RunTimeout *time.Duration `json:",omitempty"`
	// CommitIdentity is an explicit ad hoc override. Config defaults stay out of admission digests.
	CommitIdentity config.CommitIdentity `json:",omitzero"`
}

// AdhocDeps contains host execution capabilities. TaskCall is optional and is
// never invoked by a taskless run. Constructors perform no plugin/storage boot.
type RunCapabilities interface {
	GateRunner() executor.GateRunnerIface
	PromptExtractor() worker.PromptContextExtractor
	Workflow(executor.TaskSource, worker.EngineFactory, executor.Provisioner) *worker.WorkflowRunner
}
type AdhocDeps struct {
	Continuation             bool
	RuntimeInputs            runtimepath.Inputs
	ExecutionSettingsVersion int
	// SourceRoot names the git/engine checkout when it differs from ProjectRoot
	// (the run-state store root). Empty defaults to ProjectRoot.
	SourceRoot            string
	StageIdentityResolver worker.StageIdentityResolver
	// WrapSink observes the sole run sink without replacing physical reporting.
	WrapSink func(executor.EventSink) executor.EventSink
	// WrapRunOnce observes prepared, leased input in tests. Production uses the runner directly.
	WrapRunOnce        func(RunOnceFunc) RunOnceFunc
	Capabilities       RunCapabilities
	EngineFactory      worker.EngineFactory
	Provisioner        func(string, runtimepath.Layout) (executor.Provisioner, error)
	WorkflowBuilder    func(executor.TaskSource, worker.EngineFactory, executor.Provisioner) *worker.WorkflowRunner
	TaskCall           taskcoord.Call
	AuthorityCall      func(*adhoclease.Store, taskcoord.Call, string) taskcoord.Call
	TaskOwner          string
	ReferenceBootstrap func(context.Context, *adhoclease.Store) (daemonproto.AdhocIssuerBootstrap, error)
	GateNames          []string
	LeaseTiming        *AdhocLeaseTiming
}

// RunOnceFunc is the runner entry after preparation and lease acquisition.
type RunOnceFunc func(context.Context, worker.RunInput) (worker.RunObservation, error)

// DispatchOutcome exposes correlation and frozen observation, never grant tokens.
// Result names the retained local branch and head; dispatch never pushes it.
type DispatchOutcome struct {
	DetachedWarning *DetachedWarning `json:"detached_process_warning,omitempty"`
	EnqueueResult
	publisher       *outcomeWriter
	RangeCompletion *RangeCompletion       `json:"range_completion,omitempty"`
	Placement       string                 `json:"placement"`
	AdmissionKey    string                 `json:"admission_key"`
	RunID           string                 `json:"run_id"`
	TaskID          string                 `json:"task_id,omitempty"`
	DispatchedAt    time.Time              `json:"dispatched_at"`
	WorkspaceState  string                 `json:"workspace_state,omitempty"`
	Terminal        *PlacementTerminal     `json:"terminal,omitempty"`
	Queue           *EnqueueOutcome        `json:"queue,omitempty"`
	Observation     *worker.RunObservation `json:"observation,omitempty"`
	// EngineProvenance names the run-default selected engine and effective
	// model (dispatch executor and --model). It is recorded for an ad hoc
	// outcome and rendered by every surface. Per-stage effective selections
	// travel in Observation.StageProvenance.
	EngineProvenance  *executor.EngineProvenance    `json:"engine_provenance,omitempty"`
	Result            *ResultReference              `json:"result_reference,omitempty"`
	ArtifactRecovery  *executor.ArtifactRecovery    `json:"artifact_recovery,omitempty"`
	Recovery          *AdhocRecovery                `json:"recovery,omitempty"`
	BindingSettlement *adhoclease.BindingSettlement `json:"binding_settlement,omitempty"`
	SnapshotStatus    executor.SnapshotStatus       `json:"snapshot_status,omitempty"`
	SnapshotDeadline  bool                          `json:"snapshot_deadline_exceeded,omitempty"`
	RunTimeout        *AdhocRunTimeout              `json:"run_timeout,omitempty"`

	LeaseBranchDisposition *executor.LeaseBranchDisposition `json:"lease_branch_disposition,omitempty"`
}
type ResultReference struct {
	Kind              string `json:"kind"`
	ResultKind        string `json:"result_kind,omitempty"`
	RepositoryLocator string `json:"repository_locator"`
	RefName           string `json:"ref_name"`
	HeadCommit        string `json:"head_commit"`
	BaseCommit        string `json:"base_commit"`
}

// PreparedDispatch freezes preparation, with submission ownership only for the
// newly admitted invocation. A replay cannot acquire another attempt or engine.
type PreparedDispatch struct {
	parked                *continuation
	maintenanceContext    context.Context
	maintenanceFinish     func() error
	maintenanceOnce       sync.Once
	preparation           *preparationBudget
	mu                    sync.Mutex
	submitted, owner      bool
	service               *Service
	pool                  *PreparedEnqueue
	named                 *preparedNamedPlacement
	admission             admissionstore.Record
	input                 DispatchInput
	spec                  json.RawMessage
	workflow              *executor.WorkflowSpec
	admissionSurface      string
	transition            func(string, string) bool
	config                ConfigSnapshot
	storeID               string
	storeRoot             string
	leaseTiming           AdhocLeaseTiming
	commitIdentity        config.CommitIdentity
	dispatchTimeout       time.Duration
	dispatchTimeoutSource executor.TimeoutSource
	runTimeout            adhocRunTimeout
	rangePlan             *worker.WorkflowRangePlan
	rangePosition         *daemonproto.TaskRangePosition
	rangePredecessor      *runstate.RangeHandoff
}

// FinalizeSession abandons only an untransferred pool preparation. Ad hoc
// preparation acquires no lease, policy guard or execution resource.
func (p *PreparedDispatch) FinalizeSession(ctx context.Context) {
	if p.maintenanceFinish != nil {
		defer p.maintenanceOnce.Do(func() {
			if err := p.maintenanceFinish(); err != nil {
				slog.Error("dispatch cohort close failed", "error", err)
			}
		})
	}

	if p.pool != nil {
		p.pool.FinalizeSession(ctx)
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if !p.submitted {
		p.preparation.release()
	}
}

var ErrDispatchReplay = errors.New("dispatch already admitted; inspect its receipts rather than rerun")

// Dispatch executes placement=adhoc directly through the shared run-once seam,
// using core-owned authority and a per-lease workspace. Taskless prompts require
// no task creator, task store, queue or worker registration. Placement=pool keeps
// the existing queue submission contract. The returned error retains seam types.
func (s *Service) Dispatch(ctx context.Context, input DispatchInput) (DispatchOutcome, error) {
	cfg, err := s.SnapshotConfig()
	if err != nil {
		return DispatchOutcome{}, err
	}
	p, err := s.PrepareDispatch(ctx, input, cfg)
	if err != nil {
		return DispatchOutcome{}, err
	}
	defer p.FinalizeSession(ctx)
	return p.Submit(ctx)
}
func (s *Service) PrepareDispatch(ctx context.Context, input DispatchInput, cfg ConfigSnapshot) (*PreparedDispatch, error) {
	if input.RunTimeout != nil {
		if input.Placement != "adhoc" {
			return nil, RefuseInput(ReasonFlagUnsupported, errors.New("--timeout requires --placement adhoc"))
		}
		duration := *input.RunTimeout
		if duration <= 0 {
			return nil, RefuseInput(ReasonTimeoutInvalid, errors.New("--timeout must be positive"))
		}
		input.RunTimeout = &duration
	}
	if input.CommitIdentity != (config.CommitIdentity{}) && input.Placement != "adhoc" {
		return nil, RefuseInput(ReasonFlagUnsupported, errors.New("commit_identity requires placement adhoc"))
	}
	named, err := s.resolveNamedPlacement(ctx, input.Placement)
	if err != nil {
		return nil, err
	}
	var supplied []runtimepath.Inputs
	if s.deps.Adhoc != nil {
		supplied = []runtimepath.Inputs{s.deps.Adhoc.RuntimeInputs}
	}
	// The cohort interest names the real source checkout, never a keyed run-state
	// store, so maintenance guards the directory the run would write.
	interest := s.deps.ProjectRoot
	if s.deps.Adhoc != nil && s.deps.Adhoc.SourceRoot != "" {
		interest = s.deps.Adhoc.SourceRoot
	}
	ctx, finish, err := maintenance.StartHost(ctx, interest, "dispatch", supplied...)
	if err != nil {
		return nil, err
	}
	prepared, err := prepareAttempt(s, ctx, func(ctx context.Context) (*PreparedDispatch, error) { return s.prepareDispatch(ctx, input, cfg, named) })
	if err != nil {
		return nil, errors.Join(err, finish())
	}
	prepared.maintenanceContext = ctx
	prepared.maintenanceFinish = finish
	return prepared, nil
}

func (s *Service) prepareDispatch(ctx context.Context, input DispatchInput, cfg ConfigSnapshot, named *NamedPlacementProvider) (*PreparedDispatch, error) {
	if err := s.checkExecutionBinding(); err != nil {
		return nil, err
	}
	cfg.ExecutorDefaults = cfg.ExecutorDefaults.Clone()
	input.ExecutorOptions = cloneOptions(input.ExecutorOptions)
	normalized, err := placement.Normalize(input.Placement)
	if err != nil {
		return nil, err
	}
	input.Placement = normalized
	if named != nil {
		p := &PreparedDispatch{service: s, input: input, config: cfg, parked: continuing(ctx)}
		return s.prepareNamedPlacement(ctx, p, *named)
	}
	if input.StageRange != nil {
		copy := *input.StageRange
		input.StageRange = &copy
	}
	if err := validateRangeInput(input); err != nil {
		return nil, err
	}
	p := &PreparedDispatch{service: s, input: input, config: cfg, parked: continuing(ctx)}
	if input.Placement == "pool" || input.TaskID != "" {
		p.admissionSurface = ManagedRunAdmissionSurface
		if err := p.validateRunAdmission(); err != nil {
			return nil, err
		}
	}
	if input.Placement == "pool" {
		q, err := s.prepareEnqueue(ctx, input.EnqueueInput, cfg)
		if err != nil {
			return nil, err
		}
		p.pool = q
		return p, nil
	}
	a := s.deps.Adhoc
	if a == nil || a.Capabilities == nil || a.EngineFactory == nil || a.Capabilities.GateRunner() == nil || a.Capabilities.PromptExtractor() == nil {
		return nil, errors.New("ad hoc execution capabilities unavailable")
	}
	p.leaseTiming, err = ResolveAdhocLeaseTiming(a.LeaseTiming)
	if err != nil {
		return nil, err
	}
	if input.Target != "" || input.TargetRoot != "" || input.ProviderOptions != nil {
		return nil, errors.New("ad hoc dispatch requires host placement without queue routing options")
	}
	// The source is the git/engine checkout; the store root is where its run
	// state lives. A non-project source keeps its state under the runtime root,
	// keyed by the canonical source path. Resolve is pure: the store directory
	// (and its source marker) is created later, after the engine-readiness
	// preflight, so a readiness refusal leaves the runtime root untouched.
	source := a.SourceRoot
	if source == "" {
		source = s.deps.ProjectRoot
	}
	resolved, err := adhocstate.Resolve(ctx, a.RuntimeInputs, source)
	if err != nil {
		return nil, err
	}
	root := resolved.SourceRoot
	if !filepath.IsAbs(root) {
		return nil, errors.New("ad hoc source must be an absolute physical project root")
	}
	if input.Root != "" {
		given, err := filepath.EvalSymlinks(input.Root)
		if err != nil || given != root {
			return nil, errors.New("ad hoc cwd is provisioned per lease; root must name the source project")
		}
	}
	p.input.Root = root
	p.storeRoot = resolved.StoreRoot
	if input.TaskID == "" && input.Prompt == "" {
		return nil, errors.New("task_id or prompt is required")
	}
	// A fresh stored task can report workflow absence alongside executor
	// ambiguity. Only defer that specific refusal through the selection reads.
	collectInputs := input.TaskID != "" && p.parked == nil
	var missingEngine *executor.ExecutorRequiredError
	if s.deps.Registry != nil {
		engine, err := ResolveRegistryEngine(s.deps.Registry, input.Executor, cfg.DefaultExecutor)
		if err != nil && (!collectInputs || !errors.As(err, &missingEngine)) {
			return nil, err
		}
		p.input.Executor = engine
	} else if input.Executor == "" {
		return nil, errors.New("executor is required")
	}
	model, err := s.resolveRequestModel(ctx, input.Executor, input.Model)
	if err != nil {
		return nil, err
	}
	p.input.Model = model
	var quest *iexecutor.Quest
	if input.TaskID != "" {
		if err := s.checkAdmissionBinding(); err != nil {
			return nil, err
		}
		if a.TaskCall == nil || a.TaskOwner == "" || s.deps.Hydration == nil || s.deps.Hydration.Hydrator == nil || s.deps.Hydration.Lifecycle == nil || s.deps.PrerequisitePolicy == nil {
			return nil, errors.New("task-backed ad hoc policy unavailable")
		}
		task, err := s.deps.Hydration.Lifecycle.Get(ctx, input.TaskID)
		if err != nil {
			return nil, err
		}
		if task == nil {
			return nil, errors.New("task not found")
		}
		name, spec, processName, err := s.resolveRequiredTaskWorkflow(ctx, input.TaskID, input.Workflow)
		if collectInputs && (missingEngine != nil || err != nil) {
			return nil, p.missingInputs(missingEngine, spec, err)
		}
		if err != nil {
			return nil, err
		}
		p.input.Workflow = name
		if err := p.attachWorkflow(spec, processName); err != nil {
			return nil, err
		}
		policy, err := s.deps.PrerequisitePolicy(ctx, *task, input.Force)
		if err != nil {
			return nil, err
		}
		if !policy.MayBegin {
			return nil, errors.New(FormatDispatchBlocked(policy))
		}
		quest, err = s.deps.Hydration.Hydrator.Hydrate(ctx, map[string]any{"task_id": input.TaskID})
		if err != nil {
			return nil, err
		}
		if quest == nil {
			return nil, errors.New("task hydration returned no input")
		}
		if quest.Task.ID != "" && quest.Task.ID != input.TaskID {
			return nil, errors.New("hydrated task identity differs from requested task")
		}
		if input.Prompt != "" {
			quest.Task.Description = input.Prompt
		}
		raw, err := a.TaskCall(ctx, daemonproto.MethodTaskAdhocContract, json.RawMessage(`{"version":2}`))
		if err != nil {
			return nil, err
		}
		contract, err := daemonproto.DecodeAdhocContractResult(raw)
		if err != nil {
			return nil, err
		}
		if !contract.Supported || contract.SourceRoot != root || contract.Audience != a.TaskOwner {
			return nil, errors.New("task coordination attachment incompatible")
		}
		p.storeID = contract.StoreID
		position, err := p.prepareRange(ctx)
		if err != nil {
			return nil, err
		}
		if p.workflow != nil {
			if s.deps.WorkflowStartStateResolver == nil {
				return nil, errors.New("task-backed workflow start-state resolver unavailable")
			}
			wf := *p.workflow
			if position != nil {
				if err := p.applyRangePosition(ctx, &wf, *position); err != nil {
					return nil, err
				}
			} else if err := s.applyPluginStartState(ctx, &wf, p.workflow.ProcessName, input.TaskID, task.Status, recordedCursor(ctx), p.parked == nil); err != nil {
				return nil, err
			}
			p.workflow = &wf
		}
	} else {
		quest = &iexecutor.Quest{Task: iexecutor.TaskIdentity{Title: TruncateTitle(input.Prompt, 120), Description: input.Prompt}}
		if err := p.resolveAdhocWorkflow(); err != nil {
			return nil, err
		}
		if err := p.validateRunAdmission(); err != nil {
			return nil, err
		}
	}
	if err := p.checkRangeStart(); err != nil {
		return nil, err
	}
	if quest.Context.Extra != nil {
		delete(quest.Context.Extra, "root")
	}
	executionContract, err := p.executionContract()
	if err != nil {
		return nil, err
	}
	p.dispatchTimeout, p.dispatchTimeoutSource = resolveDispatchTimeout(p.input, p.config, executionContract)
	if p.workflow != nil {
		staged := executionContract
		staged.Model = p.input.Model
		if err := checkStageModels(p.workflow, p.input.Executor, staged); err != nil {
			return nil, err
		}
	}
	if err := s.validateAdhocWorkflowGateContext(ctx, p, executionContract); err != nil {
		return nil, err
	}
	if err := p.selectRangeSource(ctx); err != nil {
		return nil, err
	}
	p.spec, err = json.Marshal(quest)
	if err != nil {
		return nil, err
	}
	digestConfig := cfg
	if p.frozenExecutionContract() == nil {
		digestConfig.ExecutorDefaults = nil
	}
	identityInput := any(input)
	if p.rangePlan != nil {
		rangedInput := p.input
		rangedInput.AdmissionKey = ""
		identityInput = struct {
			Input       DispatchInput
			Workflow    *executor.WorkflowSpec
			Plan        *worker.WorkflowRangePlan
			Position    *daemonproto.TaskRangePosition
			Predecessor *runstate.RangeHandoff `json:",omitempty"`
		}{rangedInput, p.workflow, p.rangePlan, p.rangePosition, p.rangePredecessor}
	}
	candidate, err := s.admissionIdentity("enqueue", "adhoc", input.AdmissionKey, identityInput, digestConfig)
	if err != nil {
		return nil, err
	}
	candidate.Placement = "adhoc"
	if p.parked != nil {
		candidate.PredecessorRunID = p.parked.start.SourceRunID
	}
	if p.rangePredecessor != nil {
		candidate.PredecessorRunID = p.rangePredecessor.RunID
	}
	candidate.FrozenRequest, err = json.Marshal(struct {
		Input                    DispatchInput
		Spec                     json.RawMessage
		Workflow                 *executor.WorkflowSpec
		Execution                *executor.TaskContract         `json:",omitempty"`
		RangePlan                *worker.WorkflowRangePlan      `json:",omitempty"`
		RangePosition            *daemonproto.TaskRangePosition `json:",omitempty"`
		Predecessor              *runstate.RangeHandoff         `json:",omitempty"`
		DispatchEffectiveTimeout time.Duration
		DispatchTimeoutSource    string
	}{p.input, p.spec, p.workflow, p.frozenExecutionContract(), p.rangePlan, p.rangePosition, p.rangePredecessor, p.dispatchTimeout, string(p.dispatchTimeoutSource)})
	if err != nil {
		return nil, err
	}
	// Refuse before every admission effect. A replay is already admitted and
	// inspectable, so only a fresh admission runs the engine-auth preflight.
	// The read-only lookup deliberately does not run the daemon binding check:
	// a taskless ad hoc run must not ask for a task binding it does not use.
	// The store root is resolved but not yet created, so an unavailable engine
	// leaves neither the source nor the runtime root changed.
	if _, lookupErr := s.journalAt(p.storeRoot).Lookup(ctx, candidate.Scope, candidate.Kind, candidate.Key, candidate.Digest); lookupErr == nil {
		// already admitted
	} else if errors.Is(lookupErr, admissionstore.ErrNotFound) {
		// Resolve against the physical source, which can differ from the state store.
		resolvedConfig, err := config.Resolve(root)
		if err != nil {
			return nil, InvalidAdhocInput(fmt.Errorf("resolve %s: %w", config.CommitIdentityKey, err))
		}
		p.commitIdentity = input.CommitIdentity
		if p.commitIdentity == (config.CommitIdentity{}) {
			p.commitIdentity = resolvedConfig.CommitIdentity
		}
		if err := p.probeAdhocReadiness(ctx, executionContract); err != nil {
			return nil, err
		}
	} else {
		return nil, lookupErr
	}
	// Only now create the keyed store directory and its source marker: the
	// preflight above must be able to refuse without any effect, and the marker
	// must exist before the admission journal writes into the same store.
	ensured, err := adhocstate.Ensure(ctx, a.RuntimeInputs, p.input.Root)
	if err != nil {
		return nil, err
	}
	p.storeRoot = ensured.StoreRoot
	p.admission, p.owner, err = s.journalAt(p.storeRoot).Resolve(ctx, candidate, s.mintRunID)
	if err != nil {
		return nil, err
	}
	return p, nil
}

// Freeze the attempt baseline independently of the invocation budget.
// Staged runs resolve their selected executor and stage at each launch.
func resolveDispatchTimeout(input DispatchInput, cfg ConfigSnapshot, execution executor.TaskContract) (time.Duration, executor.TimeoutSource) {
	if execution.ExecutionSettingsVersion == 0 {
		return cfg.executorExecutionTimeout(input.Executor)
	}
	return executor.ResolveExecutionTimeoutSource(nil, nil, nil, cfg.timeoutFallback())
}

func (p *PreparedDispatch) resolveAdhocWorkflow() error {
	s := p.service
	name := p.input.Workflow
	if s.deps.ProcessResolver == nil {
		file, err := process.LoadProjectWorkflowFile(p.input.Root)
		if err != nil {
			return err
		}
		if file != nil {
			return errors.New("selected workflow requires a process resolver")
		}
	}
	if name == "" && s.deps.ProcessResolver != nil {
		active, err := s.deps.ProcessResolver.ActiveProjectWorkflow()
		if err != nil {
			return err
		}
		if active != nil && !p.input.Force {
			name = active.Definition.Name
		}
	}
	if name == "" {
		return nil
	} // True absence only; force never masks malformed selection.
	spec, processName, err := s.ResolveWorkflowSpec(name)
	if err != nil {
		return err
	}
	return p.attachWorkflow(spec, processName)
}

func (p *PreparedDispatch) attachWorkflow(spec *WorkflowEnqueueSpec, processName string) error {
	p.workflow = spec
	def, err := spec.EffectiveDefinition()
	if err != nil {
		return err
	}
	if p.admissionSurface == "" && len(def.GateBindings) != 0 {
		p.admissionSurface = WorkflowRunAdmissionSurface
	}
	p.workflow.ProcessName = processName
	sm := process.NewStateMachine(def)
	// Preparation may replace the definition's start with the plugin's answer.
	// Read the finalized workflow: it is private and immutable once preparation
	// publishes this attempt; Submit's mutex guards only submission ownership.
	p.transition = func(from, to string) bool {
		if from == "" {
			return to == p.workflow.StartState
		}
		return sm.IsLegalTransition(from, to)
	}
	return nil
}
func (p *PreparedDispatch) Submit(ctx context.Context) (out DispatchOutcome, err error) {
	cohortCtx := p.maintenanceContext
	if cohortCtx == nil {
		cohortCtx = ctx
	}
	done, scopeErr := maintenance.EnterHost(cohortCtx, p.input.Root)
	if scopeErr != nil {
		return out, scopeErr
	}
	defer func() { err = errors.Join(err, done()) }()

	if err := p.service.checkExecutionBinding(); err != nil {
		return out, err
	}
	if err := p.validateRunAdmission(); err != nil {
		return out, err
	}
	p.mu.Lock()
	if p.submitted {
		p.mu.Unlock()
		return out, ErrDispatchReplay
	}
	p.submitted = true
	p.mu.Unlock()
	if p.pool != nil {
		q, e := p.pool.Submit(ctx)
		return DispatchOutcome{Placement: "pool", AdmissionKey: q.AdmissionKey, RunID: q.RunID, TaskID: q.TaskID, DispatchedAt: q.DispatchedAt, Queue: &q}, e
	}
	if p.named != nil {
		return p.submitNamedPlacement(ctx)
	}
	runCtx, finishRun := p.preparation.executionContext(ctx)
	defer finishRun()
	ctx, finishPreparation := p.preparation.submissionContext(ctx)
	defer finishPreparation()
	defer p.preparation.release()
	if err := ctx.Err(); err != nil {
		return out, err
	}
	out = DispatchOutcome{Placement: "adhoc", AdmissionKey: p.admission.Key, RunID: p.admission.Run.RunID, TaskID: p.input.TaskID, DispatchedAt: p.admission.Run.DispatchedAt}
	out.EngineProvenance = p.engineProvenance()
	out.RunTimeout = p.runTimeout.report()
	if !p.owner {
		if p.input.TaskID != "" {
			read := lateRead{inputs: p.service.deps.Adhoc.RuntimeInputs, source: p.input.Root, store: p.storeRoot, id: out.RunID, prepared: p}
			if e := read.run(ctx); e != nil {
				return out, e
			}
		}
		return out, ErrDispatchReplay
	}
	writer, err := p.beginOutcome(cohortCtx, out.RunID)
	if err != nil {
		return out, fmt.Errorf("register run outcome: %w", err)
	}
	// Registered first so the advisory snapshot follows cleanup and outcome selection.
	var checkDetached func() *DetachedWarning
	defer func() {
		if checkDetached != nil {
			out.DetachedWarning = checkDetached()
		}
	}()
	defer func() {
		if e := writer.selectOutcome(cohortCtx, &out, err); e != nil {
			err = errors.Join(err, fmt.Errorf("outcome_unavailable: %w", e))
		}
	}()
	run, err := p.service.journalAt(p.storeRoot).Stamp(ctx, p.admission, p.service.admissionNow())
	if err != nil {
		return out, err
	}
	out.DispatchedAt = run.DispatchedAt
	resolved, err := adhocstate.Ensure(ctx, p.service.deps.Adhoc.RuntimeInputs, p.input.Root)
	if err != nil {
		return out, err
	}
	p.storeRoot = resolved.StoreRoot
	layout, err := p.service.deps.Adhoc.RuntimeInputs.Layout()
	if err != nil {
		return out, err
	}
	authority, err := admissionstore.New(filepath.Join(p.storeRoot, ".weft", "daemon.db")).OpenAdhocAuthority(ctx, layout, p.service.deps.Adhoc.RuntimeInputs)
	if err != nil {
		return out, err
	}
	defer func() { err = errors.Join(err, authority.Close()) }()
	a := p.service.deps.Adhoc
	// Refuse a fresh task-backed dispatch before Acquire mints any grant, run,
	// binding, lease or claim. A retained binding for this task would otherwise
	// collide with the unresolved-task unique index after the grant exists.
	if p.input.TaskID != "" && a.TaskOwner != "" {
		retained, checkErr := authority.RetainedTaskBinding(ctx, p.input.Root, a.TaskOwner, p.storeID, p.input.TaskID)
		if checkErr != nil {
			return out, checkErr
		}
		if retained != nil {
			read := lateRead{inputs: a.RuntimeInputs, source: p.input.Root, store: p.storeRoot, id: retained.Run, prepared: p, authority: authority, binding: retained.ID}
			if e := read.run(ctx); e != nil {
				return out, e
			}
			retained, checkErr = authority.RetainedTaskBinding(ctx, p.input.Root, a.TaskOwner, p.storeID, p.input.TaskID)
			if checkErr != nil {
				return out, checkErr
			}
			if retained != nil {
				return out, adhoclease.TaskBindingRetainedFailure(*retained)
			}
		}
	}
	ttl, cadence := p.leaseTiming.TTL, p.leaseTiming.RenewalCadence
	grant, relinquish, err := authority.AcquireForDispatch(ctx, adhoclease.GrantRequest{Admission: run, SourceRoot: p.input.Root, TaskRef: p.input.TaskID, TTL: ttl, Cadence: cadence})
	if err != nil {
		return out, err
	}
	writer.record.Attempt = grant.Run.Attempt
	var coordination *taskcoord.Adapter
	var taskBinding *adhoclease.TaskBinding
	var scoped *rangeReporter
	workspacePossible := false
	defer func() {
		cleanup, cancel := DetachedCleanupContext(ctx)
		defer cancel()
		runErr := err
		if coordination != nil {
			err = errors.Join(err, authority.RequestRevocation(cleanup, grant))
			err = errors.Join(err, coordination.ResolveOutstanding(cleanup))
			err = errors.Join(err, coordination.UnlockTask(cleanup, p.input.TaskID, coordination.Binding.ActorID))
		}
		fenceErr := authority.Fence(cleanup, grant)
		err = errors.Join(err, fenceErr)
		if coordination != nil && fenceErr == nil {
			settlement, e := authority.SettleUnissuedTaskBinding(cleanup, grant, *taskBinding)
			if e != nil {
				err = errors.Join(err, e)
			} else if settlement != nil {
				out.BindingSettlement = settlement
			}
		}
		if coordination != nil && fenceErr == nil && out.Observation != nil && out.Observation.Terminal.Confirmed {
			release, e := coordination.Request("release", struct{}{})
			if e == nil {
				_, e = coordination.Execute(cleanup, release)
				if e == nil && scoped != nil && out.Observation.Terminal.Kind == executor.TerminalReportComplete {
					var releaseOperation adhoclease.Operation
					releaseOperation, e = coordination.JournalOperation(cleanup, release.Operation.OperationID)
					if e == nil {
						out.RangeCompletion, e = scoped.settle(cleanup, *taskBinding, releaseOperation)
					}
				}
			}
			err = errors.Join(err, e)
		}
		if coordination != nil && scoped == nil && out.Observation != nil {
			terminal := out.Observation.Terminal
			if terminal.Attempted && !terminal.Confirmed && terminal.Kind == executor.TerminalReportComplete {
				veto := out.ArtifactRecovery != nil || out.Observation.UncommittedSnapshot != nil || !onlyCompleteFailure(runErr, taskBinding.ID)
				err = errors.Join(err, relinquish(cleanup, *taskBinding, veto))
			}
		}
		if _, code := ClassifyOutcome(out, err); code != 0 {
			inspect, stop := DetachedCleanupContext(ctx)
			defer stop()
			out.Recovery = retainedAdhocMaterial(inspect, authority, layout, a.RuntimeInputs, grant, taskBinding, workspacePossible)
		}
	}()
	var reporter executor.TaskSource = authority.NewReporter(grant, p.transition)
	if p.input.TaskID != "" {
		if a.ReferenceBootstrap == nil {
			return out, daemonproto.AdhocReferenceFailure("adhoc_reference_bootstrap_required")
		}
		bootstrap, e := a.ReferenceBootstrap(ctx, authority)
		if e != nil {
			return out, e
		}
		call := a.TaskCall
		if a.AuthorityCall != nil {
			call = a.AuthorityCall(authority, call, p.input.Root)
		}
		if e := taskcoord.CheckScope(ctx, grant, a.TaskOwner, p.storeID, call); e != nil {
			return out, e
		}
		actor := p.rangeAuthor(grant.OwnerID)
		if p.parked != nil {
			actor = ContinuationActor(p.parked.start, grant.Run.RunID)
		}
		binding, e := authority.RequestTaskBinding(ctx, grant, a.TaskOwner, p.storeID, actor)
		if e != nil {
			return out, e
		}
		taskBinding = &binding
		coordination = &taskcoord.Adapter{Authority: authority, Grant: grant, Binding: binding, Bootstrap: bootstrap, Call: call}
		command := daemonproto.TaskAdhocCommand{}
		if p.rangePosition != nil {
			command.ExpectedUpdatedAt = &p.rangePosition.UpdatedAt
			command.RangePrecondition = &daemonproto.TaskRangePrecondition{Entry: p.rangePlan.Range.Entry, Position: *p.rangePosition}
		}
		reserve, e := coordination.Request("reserve", command)
		if e != nil {
			return out, e
		}
		if _, e = coordination.Execute(ctx, reserve); e != nil {
			return out, e
		}
		if e = coordination.Activate(ctx); e != nil {
			return out, e
		}
		reporter, e = taskcoord.NewReporter(coordination, authority.NewReporter(grant, p.transition))
		if e != nil {
			return out, e
		}
	}
	if p.rangePlan != nil {
		scoped = &rangeReporter{TaskSource: reporter, authority: authority, grant: grant, binding: *taskBinding, plan: *p.rangePlan}
		reporter = scoped
	}
	if err := p.confirmRangeSource(ctx); err != nil {
		return out, err
	}
	provisioner, err := p.provisioner(layout)
	if err != nil {
		return out, err
	}
	factory := provisioner
	provisioner = authority.GuardWorkspace(grant, provisioner.(executor.LeaseWorkspaceProvisioner))
	if p.parked != nil {
		managed, ok := factory.(executor.ManagedStartProvisioner)
		if !ok {
			return out, executor.ErrContinuityHandoffUnavailable
		}
		provisioner = guardedStart{provisioner.(executor.LeaseWorkspaceProvisioner), managed, authority, grant}
	}
	builder := a.WorkflowBuilder
	if builder == nil {
		builder = a.Capabilities.Workflow
	}
	workflow := builder(reporter, a.EngineFactory, provisioner)
	if p.rangePlan != nil {
		if workflow == nil {
			return out, errors.New("range workflow runner unavailable")
		}
		workflow.SetWorkflowRange(p.executionRange(grant.Run.RunID))
	}
	config := worker.RunOnceConfig{StageIdentityResolver: a.StageIdentityResolver, ExecutionSettingsVersion: a.ExecutionSettingsVersion, Reporter: reporter, Provisioner: provisioner, EngineFactory: a.EngineFactory, Gates: a.Capabilities.GateRunner(), PromptContextExtractor: a.Capabilities.PromptExtractor(), Workflow: workflow, WrapSink: a.WrapSink}
	if coordination != nil {
		var declared func(context.Context) error
		if provider, ok := a.Capabilities.(interface{ ArtifactDeclaration(context.Context) error }); ok {
			declared = provider.ArtifactDeclaration
		}
		config.Artifacts = taskcoord.ArtifactHooks{Adapter: coordination, Declared: declared}
		config.Locker = coordination
		config.LockerID = coordination.Binding.ActorID
	}
	timeout := p.dispatchTimeout
	execution, executionErr := p.executionContract()
	if executionErr != nil {
		return out, executionErr
	}
	if (execution.StagedVersion() || p.rangePlan != nil) && p.workflow != nil {
		def, e := p.workflow.EffectiveDefinition()
		if e != nil {
			return out, e
		}
		sum := sha256.Sum256([]byte(p.workflow.ProcessYAML))
		store := runstate.New(filepath.Join(p.storeRoot, ".weft", "daemon.db"))
		var verifier executor.HandoffVerifier
		if p.rangePredecessor != nil {
			verifier = store.RangeVerifier(*p.rangePredecessor)
		}
		writer, e := runstate.NewAdhocWriter(ctx, store, authority, grant, taskBinding, executor.RunStateWorkflow{Name: def.Name, Version: def.Version, SHA256: hex.EncodeToString(sum[:])}, verifier)
		if e != nil {
			return out, e
		}
		writer.SetEngineProvenance(out.EngineProvenance)
		config.RunStates = writer
		if p.parked != nil {
			config.RunStates = runstate.ParkedWriter{Writer: writer, Plan: p.parked.plan, Start: p.parked.start}
		}
		if scoped != nil {
			scoped.writer = writer
		}
	}
	if config.RunStates != nil && coordination != nil {
		check := func(ctx context.Context) error { return authority.RecheckActiveGrant(ctx, grant, taskBinding) }
		if config.StageIdentityResolver == nil {
			if factory, ok := a.Capabilities.(interface {
				BindStageIdentity(executor.RunStateStore, func(context.Context) error) worker.StageIdentityResolver
			}); ok {
				config.StageIdentityResolver = factory.BindStageIdentity(config.RunStates, check)
			}
		}
		hooks := config.Artifacts.(taskcoord.ArtifactHooks)
		if factory, ok := a.Capabilities.(interface {
			BindArtifactStagePolicy(executor.ArtifactHooks, func(context.Context) error) executor.ArtifactStagePlanner
		}); ok {
			hooks.Policy = factory.BindArtifactStagePolicy(hooks, check)
		}
		config.Artifacts = hooks
	}
	lease := executor.TaskLease{CapturePark: a.Continuation && p.input.TaskID != "" && p.rangePlan == nil, Run: grant.Run, LeaseToken: grant.Run.Lease.Token, LeaseGeneration: grant.Run.Lease.Generation, ExecutionID: grant.OwnerID, TaskID: p.input.TaskID, TaskSpec: p.spec, RequiredEngine: p.input.Executor, LeaseTimeout: ttl, Workflow: p.workflow, Contract: executor.TaskContract{ExecutionSettingsVersion: execution.ExecutionSettingsVersion, ExecutorOptions: execution.ExecutorOptions, ExecutorDefaults: execution.ExecutorDefaults, ExecutionTimeout: timeout, RevisionBudget: adhocRevisionBudget, GateNames: append([]string(nil), a.GateNames...), WorkspaceMode: "worktree", Model: p.input.Model}}
	if p.parked != nil {
		lease.ParkedStart = &p.parked.start
		lease.ResumeDecisions = []executor.ResumeDecision{p.parked.decision}
	}
	if err := ctx.Err(); err != nil {
		return out, err
	}
	p.preparation.release()
	ctx = authority.ProcessContext(runtimepath.WithAdhocLayout(runCtx, layout), grant)
	ctx = cliexec.WithRunCommitIdentity(ctx, p.commitIdentity)
	runOnce := RunOnceFunc(worker.NewRunOnceExecutor(config).RunOnce)
	if a.WrapRunOnce != nil {
		runOnce = a.WrapRunOnce(runOnce)
	}
	workspacePossible = true
	ctx = executor.WithDiagnosticSanitizer(ctx, func(original string) string {
		return redaction.SanitizeDiagnosticForPublication(original, []string{p.input.Root})
	})
	ctx, checkDetached = observeDetached(ctx)
	observation, err := runOnce(ctx, worker.RunInput{RunTimeout: p.runTimeout.effective, Lease: lease, Authority: authority.Authority(grant), HostAdhoc: true, RenewalCadence: cadence, NextSequence: 1, ResultExpectation: "workspace_result"})
	out.Observation = &observation
	for _, receipt := range observation.Events {
		if receipt.Event != nil && receipt.Event.Kind == "terminal_outcome" {
			var payload struct {
				Result           *ResultReference           `json:"result_reference"`
				ArtifactRecovery *executor.ArtifactRecovery `json:"artifact_recovery"`
			}
			if e := json.Unmarshal(receipt.Event.Payload, &payload); e == nil {
				out.Result = payload.Result
				out.ArtifactRecovery = payload.ArtifactRecovery
			}
		}
	}
	if snapshot := observation.UncommittedSnapshot; snapshot != nil {
		out.SnapshotStatus, out.SnapshotDeadline = snapshot.Status, snapshot.DeadlineExceeded
		if snapshot.Ref != nil {
			out.Result = snapshotReference(*snapshot.Ref)
		}
	}
	out.LeaseBranchDisposition = observation.LeaseBranchDisposition
	if branch := out.LeaseBranchDisposition; branch != nil && branch.State == executor.LeaseBranchRemoved &&
		out.Result != nil && out.Result.RefName == branch.Ref {
		out.Result = nil
	}
	if p.rangePlan == nil && !resolved.Runtime {
		writer.delivery = &delivery{grant: grant, binding: taskBinding, executor: p.input.Executor}
	}
	return out, err
}

func snapshotReference(ref executor.WorkspaceResultRef) *ResultReference {
	return &ResultReference{Kind: "git_branch", ResultKind: executor.UncommittedSnapshotReason,
		RepositoryLocator: ref.RepositoryCommonDir, RefName: ref.Branch, BaseCommit: ref.BaseCommit, HeadCommit: ref.HeadCommit}
}

// engineProvenance names the selected executor, its adapter and the effective
// model from the engine-resolution owner's result. ResolveExecution applies the
// same precedence the engine factory uses: the explicit model when set, otherwise
// the executor default. It is nil when no executor was selected or the owner
// cannot resolve the selection.
func (p *PreparedDispatch) engineProvenance() *executor.EngineProvenance {
	if p.input.Executor == "" {
		return nil
	}
	defaults := p.config.ExecutorDefaults
	if len(defaults) == 0 && p.service.deps.Registry != nil {
		defaults = p.service.deps.Registry.ExecutionDefaults()
	}
	if len(defaults) == 0 {
		return nil
	}
	stage, err := executor.ResolveExecution(executor.TaskLease{
		RequiredEngine: p.input.Executor,
		Contract:       executor.TaskContract{Model: p.input.Model, ExecutorDefaults: defaults},
	}, nil)
	if err != nil {
		return nil
	}
	return &executor.EngineProvenance{
		RunID:    p.admission.Run.RunID,
		Executor: stage.Engine,
		Adapter:  stage.Adapter,
		Provider: iexecutor.ModelProvider(stage.Adapter, stage.Model),
		Model:    stage.Model,
	}
}

func (p *PreparedDispatch) provisioner(layout runtimepath.Layout) (executor.Provisioner, error) {
	var provider executor.Provisioner
	var err error
	if p.service.deps.Adhoc.Provisioner != nil {
		if p.rangePredecessor != nil {
			return nil, errors.New("certified range continuation requires checked managed provisioning")
		}
		provider, err = p.service.deps.Adhoc.Provisioner(p.input.Root, layout)
	} else {
		config := executor.ManagedWorktreeConfig{BaseDir: layout.Workspaces(), SourceRoot: p.input.Root}
		if p.rangePredecessor != nil {
			config.StartCommit = p.rangePredecessor.Result.HeadCommit
			config.StartResult = &p.rangePredecessor.Result
		}
		provider, err = executor.NewManagedWorktreeProvisioner(config)
	}
	if err != nil {
		return nil, err
	}
	managed, ok := provider.(executor.LeaseWorkspaceProvisioner)
	if !ok {
		return nil, errors.New("ad hoc execution requires a managed per-lease provisioner")
	}
	return runtimepath.OwnManagedProvisioner(layout, managed), nil
}

func (p *PreparedDispatch) executionContract() (executor.TaskContract, error) {
	var def *process.ProcessDefinition
	if p.workflow != nil && p.workflow.ProcessYAML != "" {
		parsed, err := p.workflow.EffectiveDefinition()
		if err != nil {
			return executor.TaskContract{}, err
		}
		def = parsed
	}
	contract := executionSettingsContract(p.workflow, def, p.input.Executor, p.input.ExecutorOptions, p.config.ExecutorDefaults)
	needsSettings := contract.ExecutionSettingsVersion != 0
	_, err := executor.ExecutionModeForPlacement("adhoc", def, contract)
	if err != nil {
		return contract, err
	}
	if needsSettings && p.service.deps.Adhoc.ExecutionSettingsVersion != executor.ExecutionSettingsVersion {
		return contract, &executor.ExecutionPlacementError{Reason: executor.ExecutionContractUnsupported, Placement: "adhoc", Capability: "execution_settings_v1"}
	}
	return contract, nil
}
func (p *PreparedDispatch) frozenExecutionContract() *executor.TaskContract {
	contract, _ := p.executionContract()
	if contract.ExecutionSettingsVersion == 0 {
		return nil
	}
	return &contract
}
