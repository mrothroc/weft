package executor

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"wefthq.dev/weft/core/gate"
)

const (
	// effectAttributionVersionV1 is the snapshot-footprint rule. It judges a
	// remote ref delta by shared-store object novelty and worktree evidence.
	effectAttributionVersionV1 = 1
	// effectAttributionVersionV2 is the attested rule. It attributes a delta
	// only from accepted ref-changing transactions the host authority recorded
	// on the run's own write channel.
	effectAttributionVersionV2 = 2
	// effectAttestedProfile names the manifest profile that carries authority
	// binding, cursor and seal evidence.
	effectAttestedProfile = "attested"
)

func validEffectAttributionVersion(version int) bool {
	return version == effectAttributionVersionV1 || version == effectAttributionVersionV2
}

// ExternalEffectAuthorityBinding identifies one invocation whose possible
// ref-write routes the host authority attests. It is persisted in the baseline
// manifest with the opening cursor before the engine can write.
type ExternalEffectAuthorityBinding struct {
	RunID        string `json:"run_id"`
	WorkspaceID  string `json:"workspace_id"`
	CommonDir    string `json:"common_dir"`
	Branch       string `json:"branch"`
	Stage        string `json:"stage"`
	ConfigDigest string `json:"config_digest"`
	Attempt      uint64 `json:"attempt"`
	Visit        uint64 `json:"visit"`
	Ordinal      uint64 `json:"ordinal"`
}

// ExternalEffectAuthorityCursor is the opaque handle returned when coverage
// opens. The host owns the mapping from handle to its durable channel state.
type ExternalEffectAuthorityCursor struct {
	Handle string `json:"handle"`
	Epoch  string `json:"epoch"`
}

// ExternalEffectTransaction is one accepted ref-changing transaction on the
// run's channel. Before is empty for creation and After is empty for deletion.
type ExternalEffectTransaction struct {
	Destination string `json:"destination"`
	Ref         string `json:"ref"`
	Before      string `json:"before"`
	After       string `json:"after"`
	Sequence    uint64 `json:"sequence"`
}

// ExternalEffectAuthoritySeal is the sealed coverage of one invocation. A
// complete seal with no accepted transactions attests that the run wrote
// nothing on its channel. An incomplete seal or a non-empty transaction list
// is material evidence.
type ExternalEffectAuthoritySeal struct {
	Epoch        string                      `json:"epoch"`
	Reason       string                      `json:"reason,omitempty"`
	Ordinal      uint64                      `json:"ordinal"`
	Complete     bool                        `json:"complete"`
	Transactions []ExternalEffectTransaction `json:"transactions,omitempty"`
}

// ExternalEffectAuthority is the host-owned launch boundary port for the
// attested (v2) attribution profile. The host binds it before the engine can
// write and seals it after execution. An engine callback cannot satisfy this
// port: the observer never derives write authority from engine output.
type ExternalEffectAuthority interface {
	Open(ctx context.Context, binding ExternalEffectAuthorityBinding) (ExternalEffectAuthorityCursor, error)
	Close(ctx context.Context, cursor ExternalEffectAuthorityCursor) (ExternalEffectAuthoritySeal, error)
}

type effectAuthorityKey struct{}

// WithExternalEffectAuthority binds a host authority to the run context. When
// present at a workspace's first invocation, the workspace uses the attested
// profile; when absent, the snapshot-footprint profile is retained.
func WithExternalEffectAuthority(ctx context.Context, authority ExternalEffectAuthority) context.Context {
	if authority == nil {
		return ctx
	}
	return context.WithValue(ctx, effectAuthorityKey{}, authority)
}

func effectAuthority(ctx context.Context) ExternalEffectAuthority {
	authority, _ := ctx.Value(effectAuthorityKey{}).(ExternalEffectAuthority)
	return authority
}

// effectAuthorityEvidence is the immutable v2 proof persisted in the manifest.
type effectAuthorityEvidence struct {
	Binding ExternalEffectAuthorityBinding `json:"binding"`
	Cursor  ExternalEffectAuthorityCursor  `json:"cursor"`
	Seal    *ExternalEffectAuthoritySeal   `json:"seal,omitempty"`
}

// selectEffectAttributionVersion chooses the rule for this invocation. It
// never downgrades a v2 workspace and never fabricates v2 evidence for a
// workspace that started under v1.
func selectEffectAttributionVersion(record *WorktreeRecord, authority ExternalEffectAuthority) (int, error) {
	if record == nil || record.ExternalEffect == nil {
		return 0, &ExternalEffectProfileError{Reason: "workspace attribution evidence unavailable"}
	}
	switch record.ExternalEffect.AttributionVersion {
	case effectAttributionVersionV2:
		if authority == nil {
			return 0, errors.New("attested attribution authority unavailable for a v2 workspace")
		}
		return effectAttributionVersionV2, nil
	case effectAttributionVersionV1:
		return effectAttributionVersionV1, nil
	case 0:
		if authority != nil {
			return effectAttributionVersionV2, nil
		}
		return effectAttributionVersionV1, nil
	default:
		return 0, &ExternalEffectProfileError{Reason: "unsupported attribution version"}
	}
}

func effectScopeForVersion(version int) string {
	if version == effectAttributionVersionV2 {
		return ExternalEffectScopeAttested
	}
	return ExternalEffectScope
}

// validateEffectAuthority enforces the persisted v2 proof shape. A pending
// record must carry a binding and cursor but no seal; a settled record must
// carry a matching seal whose completeness agrees with the status.
func validateEffectAuthority(record *WorktreeRecord, m *effectManifest) error {
	e := record.ExternalEffect
	if e.AttributionVersion != effectAttributionVersionV2 {
		if m.Profile != "" || m.Authority != nil {
			return errors.New("unexpected attested evidence")
		}
		return nil
	}
	if m.Profile != effectAttestedProfile || m.Authority == nil {
		return errors.New("attested evidence unavailable")
	}
	evidence := m.Authority
	binding := evidence.Binding
	if binding.RunID != record.RunID || binding.WorkspaceID != record.WorkspaceID || binding.CommonDir != record.CommonDir || binding.Branch != m.Branch || binding.Ordinal != e.Ordinal || binding.Attempt != m.Attempt {
		return errors.New("attested binding mismatch")
	}
	if evidence.Cursor.Handle == "" || evidence.Cursor.Epoch == "" {
		return errors.New("attested cursor unavailable")
	}
	switch e.Status {
	case "pending":
		if evidence.Seal != nil {
			return errors.New("pending attested evidence already sealed")
		}
	case "unchanged":
		if !attestedSealMatches(evidence, e.Ordinal, true) {
			return errors.New("attested seal incomplete")
		}
	case "violation":
		if !attestedSealMatches(evidence, e.Ordinal, false) {
			return errors.New("attested violation evidence unavailable")
		}
	}
	return nil
}

func attestedSealMatches(evidence *effectAuthorityEvidence, ordinal uint64, requireEmpty bool) bool {
	seal := evidence.Seal
	if seal == nil || seal.Epoch != evidence.Cursor.Epoch || seal.Ordinal != ordinal {
		return false
	}
	if requireEmpty {
		return seal.Complete && len(seal.Transactions) == 0
	}
	return len(seal.Transactions) > 0
}

// attestedEffectChanges maps the authority's accepted transactions to the
// observer's bounded diagnostic change shape. The authority has already
// enforced destination identity and ref scope.
func attestedEffectChanges(transactions []ExternalEffectTransaction) []ExternalRefChange {
	changes := make([]ExternalRefChange, 0, len(transactions))
	for _, transaction := range transactions {
		if len(changes) == effectRefChangeLimit {
			break
		}
		changes = append(changes, ExternalRefChange{
			Destination: effectDigest(transaction.Destination),
			Ref:         transaction.Ref,
			Before:      transaction.Before,
			After:       transaction.After,
		})
	}
	return changes
}

// attestedEffectConclusion carries the post-execution state for the attested
// decision. Keeping it in one value avoids a long parameter list across the
// observer and the profile-specific conclusion.
type attestedEffectConclusion struct {
	runCtx, attemptCtx                           context.Context
	ws                                           *Workspace
	ref                                          LeaseRef
	marker                                       *ExternalEffectRecord
	baseline, post                               *effectManifest
	output                                       gate.StageOutput
	engineErr                                    error
	evidence                                     *ExternalEffectEvidence
	binding                                      ExternalEffectAuthorityBinding
	cursor                                       ExternalEffectAuthorityCursor
	seal                                         ExternalEffectAuthoritySeal
	sealErr                                      error
	deltas                                       []ExternalRefChange
	after                                        map[string]map[string]string
	configuration, baselineConfiguration         string
	pendingErr, postErr, configErr, footprintErr error
}

// concludeAttestedEffect applies the v2 decision table. A sealed authority with
// an accepted in-scope transaction is a violation even when advertisements show
// no net delta. A complete empty seal with complete advertisements is unchanged,
// and the observed deltas are recorded as unattributed foreign. Any missing,
// stale, inconsistent or unresolved proof requires recovery.
func concludeAttestedEffect(in attestedEffectConclusion) (gate.StageOutput, error) {
	e := in.evidence
	sealOK := in.sealErr == nil && in.seal.Complete && in.seal.Epoch == in.cursor.Epoch && in.seal.Ordinal == in.binding.Ordinal
	evidenceOK := in.pendingErr == nil && in.postErr == nil && in.configErr == nil && in.footprintErr == nil
	configChanged := in.configErr == nil && in.configuration != in.baselineConfiguration
	if len(in.seal.Transactions) > 0 {
		e.Changes = attestedEffectChanges(in.seal.Transactions)
		e.Reason = "remote_ref_updated"
		if e.Changes[0].Before == "" {
			e.Reason = "remote_ref_created"
		} else if e.Changes[0].After == "" {
			e.Reason = "remote_ref_deleted"
		}
		e.Incomplete = !sealOK || !evidenceOK || configChanged
		manifestDigest, err := writeAttestedManifest(in.ws.RootDir, attestedManifestBase(in.post, in.baseline, in.footprintErr), in.binding, in.cursor, in.seal)
		if err != nil {
			e.Reason = "evidence_write_failed"
			return gate.StageOutput{}, errors.Join(&ExternalEffectRecoveryError{Evidence: *e, Err: err}, &ExternalEffectViolationError{Evidence: *e})
		}
		if err := settleAttestedRecord(in.runCtx, in.attemptCtx, in.ws, in.ref, in.marker, manifestDigest, "violation", effectDigest(in.after)); err != nil {
			e.Reason = "evidence_write_failed"
			return gate.StageOutput{}, errors.Join(&ExternalEffectRecoveryError{Evidence: *e, Err: err}, &ExternalEffectViolationError{Evidence: *e})
		}
		observeEffect(in.runCtx, *e, "violation")
		return gate.StageOutput{}, &ExternalEffectViolationError{Evidence: *e}
	}
	if sealOK && evidenceOK && !configChanged {
		e.Changes = nil
		e.Reason = ""
		e.Incomplete = false
		e.UnattributedChanges = boundedEffectChanges(in.deltas)
		manifestDigest, err := writeAttestedManifest(in.ws.RootDir, attestedManifestBase(in.post, in.baseline, in.footprintErr), in.binding, in.cursor, in.seal)
		if err != nil {
			e.Reason = "evidence_write_failed"
			return gate.StageOutput{}, &ExternalEffectRecoveryError{Evidence: *e, Err: err}
		}
		if err := settleAttestedRecord(in.runCtx, in.attemptCtx, in.ws, in.ref, in.marker, manifestDigest, "unchanged", effectDigest(in.after)); err != nil {
			e.Reason = "evidence_write_failed"
			return gate.StageOutput{}, &ExternalEffectRecoveryError{Evidence: *e, Err: err}
		}
		observeEffect(in.runCtx, *e, "unchanged")
		return in.output, in.engineErr
	}
	e.UnattributedChanges = boundedEffectChanges(in.deltas)
	e.Incomplete = true
	switch {
	case !sealOK:
		e.Reason = "attribution_unavailable"
	case configChanged:
		e.Reason = "destination_configuration_changed"
	case in.pendingErr != nil:
		e.Reason = "evidence_unavailable"
	case in.postErr != nil || in.footprintErr != nil:
		e.Reason = "postcheck_unreadable"
	default:
		e.Reason = "attribution_unavailable"
	}
	cause := errors.Join(in.sealErr, in.postErr, in.configErr, in.footprintErr, in.pendingErr)
	if cause == nil {
		cause = fmt.Errorf("attested attribution unavailable: seal_complete=%t epoch_match=%t ordinal_match=%t transactions=%d", in.seal.Complete, in.seal.Epoch == in.cursor.Epoch, in.seal.Ordinal == in.binding.Ordinal, len(in.seal.Transactions))
	}
	if in.seal.Reason != "" {
		cause = errors.Join(cause, errors.New(in.seal.Reason))
	}
	e.setObservationFailure("postcheck", nil, cause)
	slog.Warn("external effect recovery required", "reason", e.Reason, "run_id", e.RunID, "attempt", e.Attempt, "cause", cause.Error())
	return gate.StageOutput{}, &ExternalEffectRecoveryError{Evidence: *e, Err: cause}
}

func attestedManifestBase(post, baseline *effectManifest, footprintErr error) *effectManifest {
	if footprintErr == nil && post != nil {
		return post
	}
	return baseline
}

func writeAttestedManifest(root string, base *effectManifest, binding ExternalEffectAuthorityBinding, cursor ExternalEffectAuthorityCursor, seal ExternalEffectAuthoritySeal) (string, error) {
	sealed := *base
	sealed.Version = effectAttributionVersionV2
	sealed.Profile = effectAttestedProfile
	sealed.Authority = &effectAuthorityEvidence{Binding: binding, Cursor: cursor, Seal: &seal}
	return writeEffectManifest(root, &sealed)
}

func settleAttestedRecord(runCtx, attemptCtx context.Context, ws *Workspace, ref LeaseRef, marker *ExternalEffectRecord, digest, status, postDigest string) error {
	return updateEffectRecord(runCtx, attemptCtx, ws, ref, func(r *WorktreeRecord) error {
		if !r.ExternalEffect.matchesPending(marker) {
			return errors.New("invocation evidence changed")
		}
		copy := *r.ExternalEffect
		copy.ManifestDigest = digest
		copy.Status = status
		copy.PostDigest = postDigest
		r.ExternalEffect = &copy
		return nil
	})
}

func boundedEffectChanges(changes []ExternalRefChange) []ExternalRefChange {
	if len(changes) > effectRefChangeLimit {
		return changes[:effectRefChangeLimit]
	}
	return changes
}
