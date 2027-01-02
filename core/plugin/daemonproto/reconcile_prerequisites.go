package daemonproto

import (
	"encoding/json"
	"strings"

	"wefthq.dev/weft/core/entity"
	"wefthq.dev/weft/core/jsonstrict"
	"wefthq.dev/weft/core/reconcile"
)

const (
	CapabilityReconcilePrerequisites = "daemon:reconcile-prerequisites-v1"
	MethodReconcilePrerequisites     = "reconcile_prerequisites_v1"
)

type ReconcilePrerequisitesParams struct {
	reconcile.Identity
	Subject     entity.Ref `json:"subject"`
	ObserveOnly bool       `json:"observe_only"`
}

// PrerequisiteEvidence names one reachable predecessor, even when its
// delivery cannot be established. DeliveredCommit is a full Git object name.
type PrerequisiteEvidence struct {
	Subject         entity.Ref `json:"subject"`
	DeliveredCommit string     `json:"delivered_commit,omitempty"`
	Missing         bool       `json:"missing,omitempty"`
}

type ReconcilePrerequisitesResult struct {
	ReconcilePrerequisitesParams
	Prerequisites []PrerequisiteEvidence `json:"prerequisites"`
}

// ReconcileIntegration binds the host's ancestry check to the signed reserve.
// An empty array proves an empty set. A missing array never does.
type ReconcileIntegration struct {
	Subject       entity.Ref             `json:"subject"`
	StartCommit   string                 `json:"start_commit"`
	Prerequisites []PrerequisiteEvidence `json:"prerequisites"`
}

func ValidReconcileCommit(commit string) bool {
	return gitLandOID.MatchString(commit) && strings.Trim(commit, "0") != ""
}

func DecodeReconcilePrerequisitesParams(raw json.RawMessage) (ReconcilePrerequisitesParams, error) {
	var p ReconcilePrerequisitesParams
	if err := DecodeParams(raw, &p, "reconcile_prerequisites"); err != nil {
		return p, err
	}
	if !p.ObserveOnly || !validReconcileRef(p.Entity) || !validReconcileRef(p.Subject) || !ValidLifecycleDigest(p.DefinitionSHA256) || strings.TrimSpace(p.Revision) == "" {
		return p, Error(CodeInvalidParams, "invalid prerequisite inquiry")
	}
	return p, nil
}

func DecodeReconcilePrerequisitesResult(raw json.RawMessage, p ReconcilePrerequisitesParams) (ReconcilePrerequisitesResult, error) {
	var r ReconcilePrerequisitesResult
	bad := &reconcile.Refusal{Reason: "snapshot_mismatch", Diagnostic: "refresh the prerequisite inquiry"}
	if jsonstrict.Decode(raw, &r) != nil || r.ReconcilePrerequisitesParams != p || !r.ObserveOnly || !validPrerequisites(p.Subject, r.Prerequisites, true) {
		return r, bad
	}
	return r, nil
}

func (proof *ReconcileIntegration) valid() bool {
	return proof == nil || ValidReconcileCommit(proof.StartCommit) && validPrerequisites(proof.Subject, proof.Prerequisites, false)
}

// An observation can report missing evidence. A reserve must prove every delivery.
func validPrerequisites(subject entity.Ref, entries []PrerequisiteEvidence, allowMissing bool) bool {
	if !validReconcileRef(subject) || entries == nil {
		return false
	}
	seen := map[entity.Ref]bool{subject: true}
	for _, e := range entries {
		if !validReconcileRef(e.Subject) || seen[e.Subject] {
			return false
		}
		seen[e.Subject] = true
		if e.Missing {
			if !allowMissing || e.DeliveredCommit != "" {
				return false
			}
		} else if !ValidReconcileCommit(e.DeliveredCommit) {
			return false
		}
	}
	return true
}
