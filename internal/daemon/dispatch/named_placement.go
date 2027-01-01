package dispatch

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"unicode"
	"unicode/utf8"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/transport"
	"wefthq.dev/weft/core/process"
	"wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/internal/daemon/dispatch/admissionstore"
	"wefthq.dev/weft/internal/daemon/placement"
)

// NamedPlacementProvider is the pinned owner of one registered named placement.
type NamedPlacementProvider struct {
	// Owner is the plugin that declares the placement capability.
	Owner string
	// Component is the declaring component that serves the provider methods.
	Component string
	// TaskOwner names the plugin pinned for the task lifecycle, when known.
	TaskOwner string
	// SameOwner reports that the placement component and the pinned task
	// lifecycle binding belong to one active plugin installation. The adapter
	// compares the two bindings in one snapshot under the manager's ownership
	// lock: instance, installation source, physical directory and transport.
	SameOwner bool
	// ValidateBindings checks the pinned placement again before recovery commits.
	ValidateBindings func(string) error
	// Call uses the pinned component binding for negotiation and submission.
	Call func(ctx context.Context, method string, params json.RawMessage) (json.RawMessage, error)
}

// NamedPlacements resolves an explicitly requested named placement. It returns
// a typed daemonproto refusal for an unregistered placement or an unavailable
// provider. The composition root adapts the plugin resolver to this port, so
// dispatch never imports plugin discovery.
type NamedPlacements interface {
	ResolvePlacement(ctx context.Context, name string) (NamedPlacementProvider, error)
}

// resolveNamedPlacement resolves an explicit provider placement before
// maintenance enrollment or any effectful preparation. Built-in placements
// return nil. Every refusal here is host-authored and precedes provider
// negotiation, hydration, journal creation and any claim.
func (s *Service) resolveNamedPlacement(ctx context.Context, requested string) (*NamedPlacementProvider, error) {
	normalized, err := placement.Normalize(requested)
	if err != nil || !placement.Named(normalized) {
		return nil, err
	}
	if s.deps.Placements == nil {
		return nil, &daemonproto.UnregisteredPlacementError{Placement: normalized}
	}
	provider, err := s.deps.Placements.ResolvePlacement(ctx, normalized)
	if err != nil {
		return nil, err
	}
	if !provider.SameOwner {
		return nil, &daemonproto.PlacementOwnerMismatchError{Placement: normalized, TaskOwner: provider.TaskOwner}
	}
	return &provider, nil
}

type namedPlacementSnapshot struct {
	Contract   daemonproto.PlacementProviderContractResult
	Request    daemonproto.PlacementEnqueueRequest
	SourceRef  string
	ProviderID string `json:",omitempty"`
}

type preparedNamedPlacement struct {
	call     func(context.Context, string, json.RawMessage) (json.RawMessage, error)
	snapshot namedPlacementSnapshot
	replay   bool
}

func namedPlacementProfile(contract daemonproto.PlacementProviderContractResult) executor.PlacementExecutionProfile {
	return executor.NewPlacementExecutionProfile(executor.PlacementExecutionCapabilities{
		Name: contract.Placement, ExecutionSettingsVersion: contract.ExecutionSettingsVersion,
		RunStateVersion: contract.RunStateVersion, DelegatedGatesVersion: contract.DelegatedGatesVersion,
		ArtifactHooksVersion: contract.ArtifactHooksVersion, ManagedWorkspace: contract.ManagedWorkspace,
		SessionAffinity: contract.SessionAffinity, IndependentStageIdentity: contract.IndependentStageIdentity,
		StageRange: contract.StageRange, ContextTransfer: contract.ContextTransfer, CapacityFallback: contract.CapacityFallback,
		CompletionPolicy: executor.CompletionProviderReported, WorkerBindingVersion: 2,
	})
}

// prepareNamedPlacement checks the named profile before admitting or hydrating a task.
func (s *Service) prepareNamedPlacement(ctx context.Context, p *PreparedDispatch, provider NamedPlacementProvider) (*PreparedDispatch, error) {
	input := p.input
	if input.TaskID == "" {
		return nil, errors.New("named placement requires a stored task")
	}
	if input.Target != "" || input.TargetRoot != "" || input.ProviderOptions != nil || input.StageRange != nil || input.SchedulerOrigin != nil {
		return nil, errors.New("named placement does not support target, target_root, provider_options, stage_range or scheduler origin")
	}
	if provider.Call == nil {
		return nil, errors.New("named placement provider call unavailable")
	}
	if err := s.checkAdmissionBinding(); err != nil {
		return nil, err
	}

	root, err := filepath.EvalSymlinks(s.deps.ProjectRoot)
	if err != nil || !filepath.IsAbs(root) {
		return nil, errors.New("named placement requires an absolute physical project root")
	}
	if input.Root != "" {
		requested, err := filepath.EvalSymlinks(input.Root)
		if err != nil || requested != root {
			return nil, errors.New("named placement root must name the source project")
		}
	}
	// Caller intent is stable across changes to host config, task policy and
	// catalogue. The frozen descriptor separately fences namespace changes.
	identity, err := s.admissionIdentity("enqueue", input.Placement, input.AdmissionKey, input, ConfigSnapshot{})
	if err != nil {
		return nil, err
	}
	// Durable run identity stays scoped to the pinned daemon owner and the
	// resolved provider, as for pool: another owner never replays this run.
	identity.Scope = admissionScope(identity.Scope, provider.Owner, provider.Component, root)
	identity.Placement = input.Placement

	record, found, err := s.lookupAdmission(ctx, identity)
	if err != nil {
		return nil, err
	}
	var contract daemonproto.PlacementProviderContractResult
	if !found {
		if !validNamedText(provider.Owner, 512) {
			return nil, errors.New("named placement requires a valid provider ID")
		}
		if s.deps.SourceRevision == nil {
			return nil, errors.New("named placement source revision resolver unavailable")
		}
		sourceRef, err := s.deps.SourceRevision(ctx, root)
		if err != nil {
			return nil, err
		}
		if !validNamedSourceRevision(sourceRef) {
			return nil, errors.New("named placement requires a source HEAD commit ID")
		}
		contract, err = negotiateNamedPlacement(ctx, input.Placement, provider.Call)
		if err != nil {
			return nil, err
		}
		// Every refusal is checked and the task hydrated before the one journal
		// mint, so an admission row always carries its complete frozen request.
		request, err := s.prepareNamedRequest(ctx, p, contract, root)
		if err != nil {
			return nil, err
		}
		if request.TaskSpec, err = s.namedTaskSpec(ctx, input); err != nil {
			return nil, err
		}
		identity.FrozenRequest, err = json.Marshal(namedPlacementSnapshot{Contract: contract, Request: request, SourceRef: sourceRef, ProviderID: provider.Owner})
		if err != nil {
			return nil, err
		}
		if err := s.checkAdmissionBinding(); err != nil {
			return nil, err
		}
		if record, _, err = s.journal().Resolve(ctx, identity, s.mintRunID); err != nil {
			return nil, err
		}
	}
	snapshot, err := decodeNamedSnapshot(record)
	if err != nil {
		return nil, err
	}
	if snapshot.ProviderID != "" && snapshot.ProviderID != provider.Owner {
		return nil, namedPlacementProviderChanged()
	}
	if !found {
		if err := snapshot.checkContract(contract); err != nil {
			return nil, err
		}
	}
	if len(record.ProviderAdmissionKey) > maxNamedAdmissionKeyBytes {
		return nil, &namedAdmissionKeyTooLong{placement: input.Placement}
	}
	p.admission = record
	p.named = &preparedNamedPlacement{call: provider.Call, snapshot: snapshot, replay: found}
	return p, nil
}

// namedTaskSpec hydrates the stored task into the bounded wire task spec.
func (s *Service) namedTaskSpec(ctx context.Context, input DispatchInput) (json.RawMessage, error) {
	quest, err := s.hydrateStoredTask(ctx, input.TaskID, false)
	if err != nil {
		return nil, err
	}
	if quest.Task.ID != "" && quest.Task.ID != input.TaskID {
		return nil, errors.New("hydrated task identity differs from requested task")
	}
	if input.Prompt != "" {
		quest.Task.Description = input.Prompt
	}
	spec, err := json.Marshal(quest)
	if err != nil {
		return nil, fmt.Errorf("serialize named placement task spec: %w", err)
	}
	if len(spec) > daemonproto.MaxPlacementTaskSpecBytes {
		return nil, errors.New("named placement task spec exceeds the wire limit")
	}
	return spec, nil
}

func negotiateNamedPlacement(ctx context.Context, name string, call func(context.Context, string, json.RawMessage) (json.RawMessage, error)) (daemonproto.PlacementProviderContractResult, error) {
	params := daemonproto.PlacementProviderContractParams{Placement: name}
	wire, err := json.Marshal(params)
	if err != nil {
		return daemonproto.PlacementProviderContractResult{}, err
	}
	raw, err := call(ctx, daemonproto.MethodPlacementProviderContract, wire)
	if err != nil {
		return daemonproto.PlacementProviderContractResult{}, err
	}
	return daemonproto.DecodePlacementProviderContractResult(raw, params)
}

func validNamedSourceRevision(ref string) bool {
	if len(ref) != 40 && len(ref) != 64 {
		return false
	}
	_, err := hex.DecodeString(ref)
	return err == nil
}

func decodeNamedSnapshot(record admissionstore.Record) (namedPlacementSnapshot, error) {
	var snapshot namedPlacementSnapshot
	if err := json.Unmarshal(record.FrozenRequest, &snapshot); err != nil {
		return snapshot, err
	}
	if record.Run.Placement != snapshot.Contract.Placement {
		return snapshot, admissionstore.ErrConflict
	}
	if !validNamedSourceRevision(snapshot.SourceRef) {
		return snapshot, admissionstore.ErrLegacy
	}
	return snapshot, nil
}

func (snapshot namedPlacementSnapshot) checkContract(contract daemonproto.PlacementProviderContractResult) error {
	if snapshot.Contract.Placement != contract.Placement || snapshot.Contract.DedupNamespaceID != contract.DedupNamespaceID {
		return namedPlacementProviderChanged()
	}
	return nil
}

func namedPlacementProviderChanged() error {
	return fmt.Errorf("named placement admission provider changed: %w", admissionstore.ErrConflict)
}

func (s *Service) prepareNamedRequest(ctx context.Context, p *PreparedDispatch, contract daemonproto.PlacementProviderContractResult, root string) (daemonproto.PlacementEnqueueRequest, error) {
	input := p.input
	request := daemonproto.PlacementEnqueueRequest{
		EnqueueAdmissionFacts: daemonproto.EnqueueAdmissionFacts{
			TaskID: input.TaskID, RequiredEngine: input.Executor, Labels: map[string]string{daemonproto.PlacementLabelProjectRoot: root},
		},
		ImageSelection: input.ImageSelection,
	}
	hydration := s.deps.Hydration
	if hydration == nil || hydration.Lifecycle == nil || hydration.Hydrator == nil || s.deps.PrerequisitePolicy == nil {
		return request, errors.New("named placement requires task lifecycle, prerequisite policy and hydration")
	}
	task, err := hydration.Lifecycle.Get(ctx, input.TaskID)
	if err != nil {
		return request, fmt.Errorf("loading task %s for prerequisite check: %w", input.TaskID, err)
	}
	if task == nil {
		return request, fmt.Errorf("task %s not found", input.TaskID)
	}
	if task.ID != "" && task.ID != input.TaskID {
		return request, errors.New("stored task identity differs from requested task")
	}
	_, workflow, processName, err := s.resolveRequiredTaskWorkflow(ctx, input.TaskID, input.Workflow)
	if err != nil {
		return request, err
	}
	if workflow.HasStageOverrides() {
		return request, &executor.ExecutionPlacementError{Reason: executor.ExecutionContractUnsupported, Placement: input.Placement, Capability: "stage_overrides_v1"}
	}
	policy, err := s.deps.PrerequisitePolicy(ctx, *task, input.Force)
	if err != nil {
		return request, fmt.Errorf("prerequisite policy error: %w", err)
	}
	if !policy.MayBegin {
		return request, errors.New(FormatDispatchBlocked(policy))
	}
	if err := s.ApplyPluginStartState(ctx, workflow, processName, input.TaskID, task.Status, nil); err != nil {
		return request, err
	}
	def, err := process.ParseProcessYAML([]byte(workflow.ProcessYAML))
	if err != nil {
		return request, err
	}

	profile := namedPlacementProfile(contract)
	settings := freezeExecutionSettings(input.ExecutorOptions, contract.ExecutorDefaults)
	settings.Model = input.Model
	spec := executor.WorkflowSpec(*workflow)
	spec.ProcessName = processName
	// ResolveWorkflowExecutionBounds applies ExecutionModeWithProfile to the
	// effective entry and target, including the whole-definition feature check.
	spec.StartState, spec.TargetState, err = worker.ResolveWorkflowExecutionBounds(spec, def, profile, settings, nil)
	if err != nil {
		var refusal *executor.ExecutionPlacementError
		if errors.As(err, &refusal) {
			return request, fmt.Errorf("%w; choose a placement that supports the workflow's required capability", err)
		}
		return request, err
	}
	if err := executor.CheckStageModelsWithProfile(profile, def, spec.StartState, spec.TargetState, executor.TaskLease{
		RequiredEngine: input.Executor, Contract: settings,
	}); err != nil {
		return request, err
	}

	request.Workflow = &spec
	digest := sha256.Sum256([]byte(spec.ProcessYAML))
	request.WorkflowSHA256 = hex.EncodeToString(digest[:])
	request.Contract = withExecutionSettings(daemonproto.EnqueueContract{
		ExecutionTimeout: ExecutionTimeoutContractStringFor(p.config.ExecutionTimeout),
		RevisionBudget:   10,
		WorkspaceMode:    "worktree",
		Model:            input.Model,
	}, settings)
	return request, checkNamedRequest(request, contract)
}

// Check the caller-controlled fields before journal minting and hydration.
func checkNamedRequest(request daemonproto.PlacementEnqueueRequest, contract daemonproto.PlacementProviderContractResult) error {
	if !validNamedText(request.TaskID, 512) || !validNamedText(request.Labels[daemonproto.PlacementLabelProjectRoot], 4096) {
		return errors.New("invalid named placement task ID or source root")
	}
	if request.RequiredEngine != "" {
		// The core resolver owns catalogue lookup and its typed refusal.
		if _, err := executor.ResolveExecution(executor.TaskLease{RequiredEngine: request.RequiredEngine, Contract: executor.TaskContract{ExecutorDefaults: contract.ExecutorDefaults}}, nil); err != nil {
			return err
		}
	}
	image := request.ImageSelection
	if image != "" && !daemonproto.ValidPlacementImageSelection(image) {
		return errors.New("invalid image selection")
	}
	spec := request.Workflow
	if !validNamedText(spec.ProcessName, 512) || !validNamedText(spec.StartState, 512) || !validNamedText(spec.TargetState, 512) {
		return errors.New("invalid named placement workflow name or bounds")
	}
	raw, err := json.Marshal(request.Contract)
	if err != nil {
		return err
	}
	return daemonproto.ValidatePlacementExecutionContract(raw, contract)
}

func validNamedText(value string, limit int) bool {
	return strings.TrimSpace(value) != "" && len(value) <= limit && utf8.ValidString(value) && !strings.ContainsFunc(value, unicode.IsControl)
}

func (p *PreparedDispatch) submitNamedPlacement(ctx context.Context) (out DispatchOutcome, err error) {
	ctx, cancel := p.preparation.submissionContext(ctx)
	defer cancel()
	defer p.preparation.release()
	var effectErr error
	err = p.service.withOccurrenceEffectRetry(ctx, p.admission, func() error {
		out, effectErr = p.submitNamedPlacementLocked(ctx)
		// Lock contention may retry acquisition. Once inside, send errors leave
		// the journal ready for the next authorized exact-key replay.
		return nil
	})
	return out, errors.Join(err, effectErr)
}

func (p *PreparedDispatch) submitNamedPlacementLocked(ctx context.Context) (DispatchOutcome, error) {
	s := p.service
	r := p.admission
	out := DispatchOutcome{Placement: r.Run.Placement, AdmissionKey: r.Key, RunID: r.Run.RunID, TaskID: p.input.TaskID, DispatchedAt: r.Run.DispatchedAt}
	if err := s.checkAdmissionBinding(); err != nil {
		return out, err
	}
	journal := s.journal()
	state, err := journal.ReadSubmission(ctx, r)
	if err != nil {
		return out, err
	}
	if state.Sealed {
		return out, admissionstore.ErrRejected
	}
	if state.RecoveryID != "" || state.Generation != r.ObservedRecoveryGeneration {
		return out, admissionstore.ErrRecovery
	}
	if state.Outcome == "accepted" && state.Named == nil {
		return out, admissionstore.ErrConflict
	}
	out.WorkspaceState = state.Named.WorkspaceState()
	if p.named.replay && (out.WorkspaceState == "" || out.WorkspaceState == admissionstore.WorkspacePending) {
		contract, err := negotiateNamedPlacement(ctx, out.Placement, p.named.call)
		if err == nil {
			err = p.named.snapshot.checkContract(contract)
		}
		if err != nil {
			if out.WorkspaceState == admissionstore.WorkspacePending {
				err = &namedWorkspacePendingError{runID: out.RunID, cause: err}
			}
			return out, err
		}
	}
	if state.Outcome != "accepted" {
		invocation, err := journal.BeginSubmission(ctx, r, admissionstore.DedupContract, p.named.snapshot.Contract.DedupNamespaceID, s.admissionNow(), p.namedEnqueueEnvelope)
		if err != nil {
			return out, err
		}
		out.DispatchedAt = invocation.Run.DispatchedAt
		state, err = p.sendNamedEnqueue(ctx, journal, invocation)
		if err != nil {
			return out, err
		}
	}
	out.WorkspaceState = state.Named.WorkspaceState()
	return p.submitNamedWorkspace(ctx, journal, state, out)
}

func (p *PreparedDispatch) namedEnqueueEnvelope(run executor.RunAdmission) ([]byte, error) {
	snapshot := p.named.snapshot
	request := snapshot.Request
	request.AdmissionKey = p.admission.ProviderAdmissionKey
	request.Run = run
	body, err := json.Marshal(request)
	if err != nil {
		return nil, err
	}
	digest, err := daemonproto.DispatchRequestDigest(body)
	if err != nil {
		return nil, err
	}
	envelope := daemonproto.EnqueueParams{
		RunContractVersion: snapshot.Contract.RunContractVersion,
		Request:            body, AvailableExecutors: []string{},
		ExpectedDedupNamespaceID: snapshot.Contract.DedupNamespaceID,
		RequestDigest:            digest,
	}
	wire, err := json.Marshal(envelope)
	if err != nil {
		return nil, err
	}
	if _, _, err := daemonproto.DecodePlacementEnqueueParams(wire, snapshot.Contract); err != nil {
		return nil, err
	}
	return wire, nil
}

func (p *PreparedDispatch) sendNamedEnqueue(ctx context.Context, journal *admissionstore.Store, invocation admissionstore.Invocation) (admissionstore.Submission, error) {
	r := p.admission
	contract := p.named.snapshot.Contract
	envelope, _, err := daemonproto.DecodePlacementEnqueueParams(invocation.Request, contract)
	if err != nil {
		return admissionstore.Submission{}, err
	}
	if err := p.service.checkAdmissionBinding(); err != nil {
		return admissionstore.Submission{}, err
	}
	raw, err := p.named.call(ctx, daemonproto.MethodEnqueue, invocation.Request)
	result := "unknown"
	if err == nil {
		_, err = daemonproto.DecodePlacementEnqueueResult(raw, envelope, contract)
		if err == nil {
			persist, cancel := DetachedCleanupContext(ctx)
			defer cancel()
			return journal.FinishNamedAcceptance(persist, r, invocation.Token, raw)
		}
	} else {
		var protocolErr *transport.ProtocolError
		if errors.As(err, &protocolErr) && protocolErr.Code == daemonproto.CodePlacementProviderRefused {
			refusal, decodeErr := daemonproto.DecodePlacementProviderRefusal(protocolErr, r.Run.Placement)
			err = decodeErr
			if decodeErr == nil {
				err = refusal
				if !refusal.Retryable {
					result = "rejected"
				}
			}
		}
	}
	persist, cancel := DetachedCleanupContext(ctx)
	defer cancel()
	state, finishErr := journal.FinishSubmission(persist, r, invocation.Token, result)
	return state, errors.Join(err, finishErr)
}

type namedWorkspacePendingError struct {
	runID string
	cause error
}

func (e *namedWorkspacePendingError) Error() string {
	var restart interface{ DaemonRestartRequired() bool }
	if errors.As(e.cause, &restart) && restart.DaemonRestartRequired() {
		return fmt.Sprintf("accepted run %q has a pending workspace upload. Restart the daemon before exact-key replay", e.runID)
	}
	return fmt.Sprintf("accepted run %q has a pending workspace upload. An exact-key replay resumes the upload", e.runID)
}

func (e *namedWorkspacePendingError) Unwrap() error { return e.cause }

func (p *PreparedDispatch) submitNamedWorkspace(ctx context.Context, journal *admissionstore.Store, state admissionstore.Submission, out DispatchOutcome) (DispatchOutcome, error) {
	snapshot := p.named.snapshot
	envelope, request, err := daemonproto.DecodePlacementEnqueueParams(state.Request, snapshot.Contract)
	if err != nil {
		return out, err
	}
	accepted, err := daemonproto.DecodePlacementEnqueueResult(state.Named.AcceptedResult, envelope, snapshot.Contract)
	if err != nil {
		return out, err
	}
	out.DispatchedAt = accepted.RunAdmission.DispatchedAt
	params := daemonproto.PlacementTerminalReceiptParams{
		RunAdmission: accepted.RunAdmission, AdmissionKey: accepted.AdmissionKey, DedupNamespaceID: accepted.DedupNamespaceID,
	}
	switch out.WorkspaceState {
	case admissionstore.WorkspaceExpired:
		return out, &daemonproto.WorkspaceAdmissionExpiredError{PlacementTerminalReceiptParams: params}
	case admissionstore.WorkspacePending:
		upload := daemonproto.WorkspaceUploadRequest{
			PlacementTerminalReceiptParams: params,
			TaskID:                         request.TaskID, SourceRoot: request.Labels[daemonproto.PlacementLabelProjectRoot], SourceRef: snapshot.SourceRef, RequestDigest: envelope.RequestDigest,
		}
		expired, err := p.uploadNamedWorkspace(ctx, journal, upload)
		if err != nil {
			return out, &namedWorkspacePendingError{runID: out.RunID, cause: err}
		}
		if expired != nil {
			out.WorkspaceState = admissionstore.WorkspaceExpired
			return out, expired
		}
		out.WorkspaceState = admissionstore.WorkspaceStaged
	}
	out.Terminal, err = p.observeNamedTerminal(ctx, journal, params)
	return out, err
}

func (p *PreparedDispatch) uploadNamedWorkspace(ctx context.Context, journal *admissionstore.Store, upload daemonproto.WorkspaceUploadRequest) (*daemonproto.WorkspaceAdmissionExpiredError, error) {
	wire, err := json.Marshal(upload)
	if err != nil {
		return nil, err
	}
	if err := p.service.checkAdmissionBinding(); err != nil {
		return nil, err
	}
	raw, err := p.named.call(ctx, daemonproto.MethodPlacementUploadWorkspace, wire)
	if err != nil {
		var protocolErr *transport.ProtocolError
		if !errors.As(err, &protocolErr) || protocolErr.Code != daemonproto.CodePlacementWorkspaceExpired {
			var unverified *daemonproto.WorkspaceAdmissionExpiredError
			if errors.As(err, &unverified) {
				return nil, errors.New("unverified placement workspace expiry")
			}
			return nil, err
		}
		expired, err := daemonproto.DecodeWorkspaceAdmissionExpired(protocolErr, upload.PlacementTerminalReceiptParams)
		if err != nil {
			return nil, err
		}
		persist, cancel := DetachedCleanupContext(ctx)
		defer cancel()
		if err := journal.FinishNamedWorkspace(persist, p.admission, nil, true); err != nil {
			return nil, err
		}
		return expired, nil
	}
	receipt, err := daemonproto.DecodeWorkspaceUploadReceipt(raw, upload)
	if err != nil {
		return nil, err
	}
	persist, cancel := DetachedCleanupContext(ctx)
	defer cancel()
	return nil, journal.FinishNamedWorkspace(persist, p.admission, &receipt, false)
}
