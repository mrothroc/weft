package executor

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"wefthq.dev/weft/core/gate"
)

const (
	ExternalEffectScope = "configured_git_refs_v1"
	// ExternalEffectScopeAttested is the scope string for the v2 attested
	// profile. It covers every ref the run's bound channel could update, not
	// only refs visible in a read advertisement.
	ExternalEffectScopeAttested = "configured_git_refs_v2"
	// These defaults bound every observation phase, including baseline ref
	// advertisement reads. Tests that want a tight postcheck deadline must not
	// lower EndpointTimeout when baseline setup runs under the same budget: a
	// 2s endpoint timeout can expire during the baseline read under host load.
	// Prefer proving the phase under test from observed outcomes and strict-read
	// logs rather than from an artificial deadline.
	DefaultExternalEffectCheckTimeout    = 30 * time.Second
	DefaultExternalEffectEndpointTimeout = 10 * time.Second
)

// ExternalEffectErrorClass describes an observation failure without changing its reason.
type ExternalEffectErrorClass string

const (
	ExternalEffectErrorDeadline                  ExternalEffectErrorClass = "deadline"
	ExternalEffectErrorInvalidAdvertisement      ExternalEffectErrorClass = "invalid_advertisement"
	ExternalEffectErrorAuthentication            ExternalEffectErrorClass = "authentication"
	ExternalEffectErrorNetwork                   ExternalEffectErrorClass = "network"
	ExternalEffectErrorRedirectRefused           ExternalEffectErrorClass = "redirect_refused"
	ExternalEffectErrorRedirectPolicyUnavailable ExternalEffectErrorClass = "redirect_policy_unavailable"
	ExternalEffectErrorOutputLimit               ExternalEffectErrorClass = "output_limit"
	ExternalEffectErrorCommitTargetAbsent        ExternalEffectErrorClass = "commit_target_absent"
)

// EffectCommitTargetAbsentError records positive strict-path proof that an
// advertised target object is absent from the local object store.
type EffectCommitTargetAbsentError struct {
	OID string
}

func (e *EffectCommitTargetAbsentError) Error() string {
	if e.OID == "" {
		return "commit target absent from local object store"
	}
	return "commit target absent from local object store: " + e.OID
}

// ExternalEffectCheckOptions bounds observation, independently of engine deadlines.
// Values are invocation-local so tests can control deadlines without global races.
type ExternalEffectCheckOptions struct{ Timeout, EndpointTimeout time.Duration }
type externalEffectOptionsKey struct{}

func WithExternalEffectCheckOptions(ctx context.Context, options ExternalEffectCheckOptions) context.Context {
	return context.WithValue(ctx, externalEffectOptionsKey{}, options)
}
func effectOptions(ctx context.Context) ExternalEffectCheckOptions {
	o, _ := ctx.Value(externalEffectOptionsKey{}).(ExternalEffectCheckOptions)
	if o.Timeout <= 0 {
		o.Timeout = DefaultExternalEffectCheckTimeout
	}
	if o.EndpointTimeout <= 0 {
		o.EndpointTimeout = DefaultExternalEffectEndpointTimeout
	}
	return o
}

type ExternalEffectInvocation struct {
	Required bool
	Stage    string
	Visit    uint64
}
type ExternalRefChange struct{ Destination, Ref, Before, After string }

// ExternalEffectEvidence contains host observations, never remote write authority.
// An unchanged advertisement cannot certify absence of other external effects.
type ExternalEffectEvidence struct {
	Scope, RunID, WorkspaceID, Stage, Reason           string
	ErrorClass                                         ExternalEffectErrorClass
	ObservationPhase, ObservationRead                  string
	ObservationDeadline                                time.Time
	Branch, Worktree                                   string
	Attempt, Visit, Invocation                         uint64
	DestinationCount                                   int
	AttributionVersion, IgnoredChanges, UnknownChanges int
	Incomplete                                         bool
	Changes                                            []ExternalRefChange
	UnattributedChanges                                []ExternalRefChange
	UnknownRefChanges                                  []ExternalRefChange
}

func (e ExternalEffectEvidence) diagnostic(code string) string {
	return fmt.Sprintf("%s: %s; scope=%s destinations=%d retained_branch=%s retained_worktree=%q", code, e.Reason, e.Scope, e.DestinationCount, e.Branch, e.Worktree)
}

func (e ExternalEffectEvidence) diagnosticWithRef(code string) string {
	message := e.diagnostic(code)
	if ref := e.TriggeringRef(); ref != "" {
		message += " ref=" + ref
	}
	if refs := e.UnknownRefs(); len(refs) > 0 {
		message += " unknown_refs=" + strings.Join(refs, ",")
	}
	return message
}

// TriggeringRef returns the first associated ref in observation order.
func (e ExternalEffectEvidence) TriggeringRef() string {
	if len(e.Changes) > 0 {
		return e.Changes[0].Ref
	}
	return ""
}

// UnattributedRefs returns the bounded diagnostic ref names in observation order.
func (e ExternalEffectEvidence) UnattributedRefs() []string {
	return effectRefNames(e.UnattributedChanges)
}

// UnknownRefs names the bounded deltas whose attribution could not be evaluated.
func (e ExternalEffectEvidence) UnknownRefs() []string { return effectRefNames(e.UnknownRefChanges) }

func effectRefNames(changes []ExternalRefChange) []string {
	refs := make([]string, 0, len(changes))
	for _, change := range changes {
		refs = append(refs, change.Ref)
	}
	return refs
}

type ExternalEffectViolationError struct{ Evidence ExternalEffectEvidence }

func (e *ExternalEffectViolationError) Error() string {
	return e.Evidence.diagnosticWithRef("EXTERNAL_EFFECT_VIOLATION")
}

type ExternalEffectCheckError struct {
	Evidence ExternalEffectEvidence
	Err      error
}

func (e *ExternalEffectCheckError) Error() string {
	return effectRefusalDiagnostic(e.Evidence, "EXTERNAL_EFFECT_CHECK_UNAVAILABLE", e.Err)
}
func (e *ExternalEffectCheckError) Unwrap() error { return e.Err }

type ExternalEffectRecoveryError struct {
	Evidence ExternalEffectEvidence
	Err      error
}

func (e *ExternalEffectRecoveryError) Error() string {
	return effectRefusalDiagnostic(e.Evidence, "EXTERNAL_EFFECT_RECOVERY_REQUIRED", e.Err)
}
func (e *ExternalEffectRecoveryError) Unwrap() error { return e.Err }

type ExternalEffectProfileError struct{ Reason string }

func (e *ExternalEffectProfileError) Error() string {
	return "EXTERNAL_EFFECT_PROFILE_UNSUPPORTED: " + e.Reason
}

func effectEvidence(lease TaskLease, ws *Workspace, invocation ExternalEffectInvocation) ExternalEffectEvidence {
	e := ExternalEffectEvidence{Scope: ExternalEffectScope, RunID: lease.Run.RunID, Attempt: lease.Run.Attempt, Stage: invocation.Stage, Visit: invocation.Visit}
	if ws != nil {
		e.WorkspaceID, e.Worktree = ws.ID, ws.RootDir
		if ws.ManagedIdentity != nil {
			e.Branch = ws.ManagedIdentity.Branch
		}
	}
	return e
}
func externalEffectError(err error) bool {
	var v *ExternalEffectViolationError
	var c *ExternalEffectCheckError
	var r *ExternalEffectRecoveryError
	var p *ExternalEffectProfileError
	return errors.As(err, &v) || errors.As(err, &c) || errors.As(err, &r) || errors.As(err, &p)
}

// ExecuteObserved brackets one actual engine call and associates remote changes
// with its observed footprint, without assigning a writer or preventing effects.
// Unconfigured destinations and metadata-only operations are outside the scope.
func ExecuteObserved(runCtx, attemptCtx context.Context, engine RuntimeEngine, lease TaskLease, ws *Workspace, invocation ExternalEffectInvocation) (outputResult gate.StageOutput, resultErr error) {
	if collector := ExecutionEvidenceCollectorFromContext(runCtx); collector != nil {
		stage := invocation.Stage
		if stage == "" {
			stage = "execute"
		}
		var finish func(error)
		attemptCtx, finish = collector.Begin(attemptCtx, stage, lease.RequiredEngine)
		defer func() { finish(resultErr) }()
	}
	defer func() { resultErr = preserveAttemptResult(runCtx, resultErr) }()
	if ws == nil || ws.ManagedIdentity == nil {
		if invocation.Required {
			return gate.StageOutput{}, &ExternalEffectProfileError{Reason: "managed acquisition identity unavailable"}
		}
		return executeAttempt(runCtx, attemptCtx, engine, lease, ws)
	}
	// Keep observation bound to the checked allocation even if an engine
	// mutates its workspace wrapper; result capture still sees that mutation.
	engineWorkspace := ws
	observationWorkspace := *ws
	identity := *ws.ManagedIdentity
	observationWorkspace.ManagedIdentity = &identity
	ws = &observationWorkspace
	e := effectEvidence(lease, ws, invocation)
	precheckStarted := time.Now().UTC()
	precheckRecorded := false
	recordPrecheck := func() {
		if precheckRecorded {
			return
		}
		precheckRecorded = true
		RecordStepTiming(runCtx, "external_effect_precheck", "precheck", invocation.Stage, invocation.Visit, precheckStarted, time.Now().UTC())
	}
	defer recordPrecheck()
	if err := CheckRunAuthority(runCtx, nil); err != nil {
		return gate.StageOutput{}, err
	}
	if err := CheckExternalEffectsSettled(runCtx, ws, ProvisionOptsFromLease(lease).Lease); err != nil {
		return gate.StageOutput{}, err
	}
	options := effectOptions(runCtx)
	baselineCtx, cancelBaseline := context.WithTimeout(runCtx, options.Timeout)
	defer cancelBaseline()
	if identity.privateStore {
		baselineCtx = context.WithValue(baselineCtx, privateObservationKey{}, &identity)
	}
	before, err := newEffectSnapshot(baselineCtx, ws.RootDir, options)
	if err != nil {
		e.Reason = "baseline_unreadable"
		endpoint := selectEffectEndpoint(err)
		if endpoint != nil {
			e.Reason = endpoint.reason()
		}
		e.setObservationFailure("baseline", endpoint, err)
		warnEffectCommandFailures(err, e.Reason)
		return gate.StageOutput{}, &ExternalEffectCheckError{Evidence: e, Err: err}
	}
	defer before.close()
	e.DestinationCount = len(before.destinations)
	ref := ProvisionOptsFromLease(lease).Lease
	currentRecord, err := managedWorkspaceIdentity(ws, ref)
	if err != nil {
		e.Reason = "baseline_unreadable"
		e.setObservationFailure("baseline", nil, err)
		warnEffectCommandFailures(err, e.Reason)
		return gate.StageOutput{}, &ExternalEffectCheckError{Evidence: e, Err: err}
	}
	authority := effectAuthority(runCtx)
	version, err := selectEffectAttributionVersion(currentRecord, authority)
	if err != nil {
		e.Reason = "attribution_unavailable"
		e.Incomplete = true
		e.setObservationFailure("baseline", nil, err)
		return gate.StageOutput{}, &ExternalEffectRecoveryError{Evidence: e, Err: err}
	}
	e.AttributionVersion, e.Scope = version, effectScopeForVersion(version)
	reader := &effectGraphReader{snapshot: before}
	footprint, previousDigest, err := loadEffectFootprint(baselineCtx, reader, ws, lease)
	if err != nil {
		e.Reason = "baseline_unreadable"
		if errors.Is(err, errEffectStorePlatformUnsupported) {
			e.Reason = "platform_unsupported"
		}
		e.setObservationFailure("baseline", nil, err)
		warnEffectCommandFailures(err, e.Reason)
		return gate.StageOutput{}, &ExternalEffectCheckError{Evidence: e, Err: err}
	}
	footprint.Version = version
	var attestedBinding ExternalEffectAuthorityBinding
	var attestedCursor ExternalEffectAuthorityCursor
	if version == effectAttributionVersionV2 {
		attestedBinding = ExternalEffectAuthorityBinding{
			RunID: lease.Run.RunID, WorkspaceID: ws.ID, CommonDir: ws.ManagedIdentity.RepositoryCommonDir,
			Branch: footprint.Branch, Stage: invocation.Stage, ConfigDigest: before.configuration,
			Attempt: lease.Run.Attempt, Visit: invocation.Visit, Ordinal: currentRecord.ExternalEffect.Ordinal + 1,
		}
		attestedCursor, err = authority.Open(baselineCtx, attestedBinding)
		if err == nil && (attestedCursor.Handle == "" || attestedCursor.Epoch == "") {
			err = errors.New("attested authority returned an incomplete cursor")
		}
		if err != nil {
			e.Reason = "attribution_unavailable"
			e.Incomplete = true
			e.setObservationFailure("baseline", nil, err)
			return gate.StageOutput{}, &ExternalEffectRecoveryError{Evidence: e, Err: err}
		}
		footprint.Profile = effectAttestedProfile
		footprint.Authority = &effectAuthorityEvidence{Binding: attestedBinding, Cursor: attestedCursor}
	}
	manifestDigest, err := writeEffectManifest(ws.RootDir, footprint)
	if err != nil {
		e.Reason = "evidence_write_failed"
		return gate.StageOutput{}, &ExternalEffectRecoveryError{Evidence: e, Err: err}
	}
	marker := &ExternalEffectRecord{AttributionVersion: version, ManifestDigest: manifestDigest, Scope: effectScopeForVersion(version), Status: "pending", Stage: invocation.Stage, Visit: invocation.Visit, ConfigDigest: before.configuration, BaselineDigest: effectDigest(before.refs)}
	if err := updateEffectRecord(runCtx, attemptCtx, ws, ref, func(r *WorktreeRecord) error {
		if r.ExternalEffect == nil || !r.ExternalEffect.settled() || r.ExternalEffect.ManifestDigest != previousDigest {
			return errors.New("unsettled invocation")
		}
		if r.ExternalEffect.AttributionVersion == effectAttributionVersionV2 && version != effectAttributionVersionV2 {
			return errors.New("attested attribution cannot be downgraded")
		}
		marker.Ordinal = r.ExternalEffect.Ordinal + 1
		if marker.Ordinal == 0 {
			return errors.New("invocation ordinal exhausted")
		}
		if version == effectAttributionVersionV2 && marker.Ordinal != attestedBinding.Ordinal {
			return errors.New("attested authority ordinal mismatch")
		}
		r.ExternalEffect = marker
		return nil
	}); err != nil {
		if loss := CheckRunAuthority(runCtx, err); loss != nil {
			return gate.StageOutput{}, loss
		}
		if cause := context.Cause(runCtx); cause != nil {
			return gate.StageOutput{}, cause
		}
		if cause := context.Cause(attemptCtx); cause != nil && errors.Is(err, cause) {
			return gate.StageOutput{}, cause
		}
		e.Reason = "evidence_write_failed"
		return gate.StageOutput{}, &ExternalEffectRecoveryError{Evidence: e, Err: err}
	}
	e.Invocation = marker.Ordinal
	observeEffect(runCtx, e, "pending")
	if err := CheckRunAuthority(runCtx, nil); err != nil {
		return gate.StageOutput{}, err
	}
	recordPrecheck()
	output, engineErr := executeAttempt(runCtx, attemptCtx, engine, lease, engineWorkspace)
	// A pending invocation must be accounted for even when the work clock
	// expired during execution. Keep the lease fence and phase limit.
	if b := budgetFrom(runCtx); b != nil {
		var cancel context.CancelFunc
		runCtx, cancel = context.WithTimeout(b.authority, options.Timeout)
		defer cancel()
	}
	if err := CheckRunAuthority(runCtx, nil); err != nil {
		return gate.StageOutput{}, err
	}
	var seal ExternalEffectAuthoritySeal
	var sealErr error
	if version == effectAttributionVersionV2 {
		seal, sealErr = authority.Close(runCtx, attestedCursor)
	}
	if version == effectAttributionVersionV1 && StartFailureDiagnostic(runCtx, engineErr) != nil {
		// The attempt's launch proof establishes that no child started.
		// A later advertisement cannot change that fact.
		err := updateEffectRecord(runCtx, attemptCtx, ws, ref, func(r *WorktreeRecord) error {
			if !r.ExternalEffect.matchesPending(marker) {
				return errors.New("invocation evidence changed")
			}
			if err := checkEffectManifest(r); err != nil {
				return err
			}
			r.ExternalEffect.Status = "unchanged"
			r.ExternalEffect.PostDigest = marker.BaselineDigest
			return nil
		})
		if err != nil {
			if loss := CheckRunAuthority(runCtx, err); loss != nil {
				return gate.StageOutput{}, loss
			}
			e.Reason = "evidence_write_failed"
			return gate.StageOutput{}, &ExternalEffectRecoveryError{Evidence: e, Err: errors.Join(err, engineErr)}
		}
		observeEffect(runCtx, e, "unchanged")
		return output, engineErr
	}
	postcheckStarted := time.Now().UTC()
	postcheckRecorded := false
	recordPostcheck := func() {
		if postcheckRecorded {
			return
		}
		postcheckRecorded = true
		RecordStepTiming(runCtx, "external_effect_postcheck", "postcheck", invocation.Stage, invocation.Visit, postcheckStarted, time.Now().UTC())
	}
	defer recordPostcheck()
	pendingErr := validatePendingEffectManifest(ws, ref, marker)
	postCtx, cancelPost := context.WithTimeout(runCtx, options.Timeout)
	defer cancelPost()
	if identity.privateStore {
		postCtx = context.WithValue(postCtx, privateObservationKey{}, &identity)
	}
	after, postErr := before.postcheck(postCtx, ws.RootDir, options)
	configuration, _, configErr := effectDestinations(postCtx, before.git, ws.RootDir)
	deltas := effectChanges(before.refs, after)
	reader = &effectGraphReader{snapshot: before, strictFootprint: len(deltas) > 0}
	postFootprint, footprintErr := reader.footprint(postCtx, ws, lease, footprint)
	if footprintErr != nil && postErr == nil && len(deltas) == 0 {
		// An empty advertisement delta needs no object attribution. Preserve
		// uncertainty for later invocations without masking result validation.
		copy := *footprint
		copy.Incomplete = true
		postFootprint, footprintErr = &copy, nil
	}
	if postFootprint != nil {
		postFootprint.Version = version
	}
	if version == effectAttributionVersionV2 {
		return concludeAttestedEffect(attestedEffectConclusion{
			runCtx: runCtx, attemptCtx: attemptCtx, ws: ws, ref: ref, marker: marker,
			baseline: footprint, post: postFootprint, output: output, engineErr: engineErr, evidence: &e,
			binding: attestedBinding, cursor: attestedCursor, seal: seal, sealErr: sealErr,
			deltas: deltas, after: after, configuration: configuration,
			pendingErr: pendingErr, postErr: postErr, configErr: configErr, footprintErr: footprintErr,
			baselineConfiguration: before.configuration,
		})
	}
	subject := postFootprint
	if footprintErr != nil {
		subject = footprint
		reader.unverifiedCensus = len(footprint.UnverifiedPacks) > 0
	} else if len(deltas) > 0 && !reader.unverifiedCensus {
		subject = reader.excludeForeignNovel(postCtx, ws.RootDir, postFootprint)
	}
	changes, ignored, unknown := reader.attribute(postCtx, ws.RootDir, subject, deltas)
	e.UnknownRefChanges = reader.unknownChanges
	if footprintErr != nil {
		// Without a post-run footprint no delta is judged disjoint.
		unknown += ignored
		ignored = 0
		e.UnknownRefChanges = append(e.UnknownRefChanges, reader.unattributedChanges...)
		e.UnknownRefChanges = e.UnknownRefChanges[:min(len(e.UnknownRefChanges), effectRefChangeLimit)]
	} else {
		e.UnattributedChanges = reader.unattributedChanges
	}
	e.IgnoredChanges, e.UnknownChanges = ignored, unknown
	e.Changes = changes
	if len(changes) > 0 {
		e.Reason = "remote_ref_updated"
		if changes[0].Before == "" {
			e.Reason = "remote_ref_created"
		} else if changes[0].After == "" {
			e.Reason = "remote_ref_deleted"
		}
	}
	e.Incomplete = pendingErr != nil || postErr != nil || configErr != nil || footprintErr != nil || e.UnknownChanges > 0 || reader.incomplete
	if configErr == nil && configuration != before.configuration {
		e.Reason = "destination_configuration_changed"
	}
	if e.Reason == "" && e.Incomplete {
		e.Reason = "postcheck_unreadable"
		endpoint := selectEffectEndpoint(postErr)
		if endpoint != nil && endpoint.redirectPolicy() {
			e.Reason = endpoint.reason()
		}
		if footprintErr != nil || e.UnknownChanges > 0 {
			e.Reason = "attribution_unavailable"
		}
		if pendingErr != nil {
			e.Reason = "evidence_unavailable"
		}
		attrErr := reader.attributionErr()
		if reader.graphDeadline != nil && !errors.Is(attrErr, reader.graphDeadline) {
			attrErr = errors.Join(reader.graphDeadline, attrErr)
		}
		cause := errors.Join(postErr, configErr, footprintErr, pendingErr, attrErr)
		if cause == nil {
			// Incomplete without an error: unattributed ref changes or an
			// unreadable object graph. Name it so the recovery always has a cause.
			cause = fmt.Errorf("external effect evidence incomplete: unknown_changes=%d graph_incomplete=%t", e.UnknownChanges, reader.incomplete)
		}
		e.setObservationFailure("postcheck", endpoint, cause)
		if e.ErrorClass == "" && e.Reason == "attribution_unavailable" &&
			postErr == nil && configErr == nil && footprintErr == nil && pendingErr == nil &&
			!subject.Incomplete && !reader.unverifiedCensus && reader.onlyAbsentTargetUnknown() {
			e.ErrorClass = ExternalEffectErrorCommitTargetAbsent
		}
		// Keep the command diagnostics in the logs for recovery.
		slog.Warn("external effect recovery required", "reason", e.Reason, "error_class", e.ErrorClass, "run_id", e.RunID, "attempt", e.Attempt, "cause", cause.Error())
		return gate.StageOutput{}, &ExternalEffectRecoveryError{Evidence: e, Err: cause}
	}
	status := "unchanged"
	var violation error
	if e.Reason != "" {
		status = "violation"
		violation = &ExternalEffectViolationError{Evidence: e}
	}
	if footprintErr == nil && pendingErr == nil {
		manifestDigest, err = writeEffectManifest(ws.RootDir, postFootprint)
	} else {
		err = errors.Join(footprintErr, pendingErr)
	}
	if err != nil {
		e.Reason = "evidence_write_failed"
		return gate.StageOutput{}, errors.Join(&ExternalEffectRecoveryError{Evidence: e, Err: err}, violation)
	}
	err = updateEffectRecord(runCtx, attemptCtx, ws, ref, func(r *WorktreeRecord) error {
		if !r.ExternalEffect.matchesPending(marker) {
			return errors.New("invocation evidence changed")
		}
		copy := *r.ExternalEffect
		copy.ManifestDigest = manifestDigest
		copy.Status = status
		copy.PostDigest = effectDigest(after)
		r.ExternalEffect = &copy
		return nil
	})
	if err != nil {
		e.Reason = "evidence_write_failed"
		return gate.StageOutput{}, errors.Join(&ExternalEffectRecoveryError{Evidence: e, Err: err}, violation)
	}
	observeEffect(runCtx, e, status)
	if violation != nil {
		return gate.StageOutput{}, violation
	}
	if identity.privateStore {
		// Gate snapshots, park and failed-run evidence all name source refs.
		// Only a settled observation can advance one from this private checkout.
		// Retain the inspected commit even on a process observation failure.
		// Propagate that failure so the workspace and capacity stay held.
		if identity.syncTip == nil || (AttemptDrainFromContext(runCtx).Unknown() && ProcessObservationFailure(engineErr) == nil) {
			return gate.StageOutput{}, errors.Join(ErrInvalidRunBinding, engineErr)
		}
		if err := identity.syncTip(runCtx); err != nil {
			return gate.StageOutput{}, &WorkspaceResultRecoveryError{RootDir: ws.RootDir, Err: errors.Join(err, engineErr)}
		}
	}
	return output, engineErr
}
func observeEffect(ctx context.Context, e ExternalEffectEvidence, status string) {
	attrs := []any{"scope", e.Scope, "profile", "managed_git", "destinations", e.DestinationCount, "status", status, "retained_branch", e.Branch, "retained_worktree", e.Worktree, "ignored_changes", e.IgnoredChanges}
	if len(e.UnattributedChanges) > 0 {
		attrs = append(attrs, "unattributed_refs", e.UnattributedRefs())
	}
	if len(e.UnknownRefChanges) > 0 {
		attrs = append(attrs, "unknown_refs", e.UnknownRefs())
	}
	if ref := e.TriggeringRef(); ref != "" {
		attrs = append(attrs, "ref", ref)
	}
	slog.Info("external effect observation", attrs...)
	if s := RunEventSessionFromContext(ctx); s != nil {
		payload := map[string]any{"scope": e.Scope, "status": status, "destinations": e.DestinationCount, "invocation": e.Invocation, "attribution_version": e.AttributionVersion, "ignored_changes": e.IgnoredChanges, "unknown_changes": e.UnknownChanges}
		if len(e.UnattributedChanges) > 0 {
			payload["unattributed_changes"] = e.UnattributedChanges
		}
		if len(e.UnknownRefChanges) > 0 {
			payload["unknown_ref_changes"] = e.UnknownRefChanges
		}
		if ref := e.TriggeringRef(); ref != "" {
			payload["ref"] = ref
		}
		_, _ = s.emit(ctx, "external_effect_observation", payload)
	}
}
