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
// delivery cannot be established. Commit is a full Git object name.
type PrerequisiteEvidence struct {
	Subject entity.Ref `json:"subject"`
	Commit  string     `json:"commit,omitempty"`
	Missing bool       `json:"missing,omitempty"`
}

type ReconcilePrerequisitesResult struct {
	ReconcilePrerequisitesParams
	Prerequisites []PrerequisiteEvidence `json:"prerequisites"`
}

// ReconcileIntegration binds the host's ancestry check to the signed reserve.
// An empty array proves an empty set. A missing array never does.
type ReconcileIntegration struct {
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
	if jsonstrict.Decode(raw, &r) != nil || r.ReconcilePrerequisitesParams != p || !r.ObserveOnly || r.Prerequisites == nil {
		return r, bad
	}
	seen := map[entity.Ref]bool{p.Subject: true}
	for _, e := range r.Prerequisites {
		if !validReconcileRef(e.Subject) || seen[e.Subject] || e.Missing && e.Commit != "" || !e.Missing && !ValidReconcileCommit(e.Commit) {
			return r, bad
		}
		seen[e.Subject] = true
	}
	return r, nil
}
