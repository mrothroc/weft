package daemonproto

import (
	"encoding/json"
	"strings"

	"wefthq.dev/weft/core/entity"
	"wefthq.dev/weft/core/jsonstrict"
	"wefthq.dev/weft/core/reconcile"
	"wefthq.dev/weft/core/result"
)

const CapabilityReconcileActions = "daemon:reconcile-actions-v1"
const MethodReconcileActions = "reconcile_actions_v1"

// ReconcileActionsParams names a completed observation, never an executable command.
type ReconcileActionsParams struct {
	reconcile.Identity
	Target      string          `json:"target"`
	Next        *reconcile.Edge `json:"next,omitempty"`
	ObserveOnly bool            `json:"observe_only"`
}

// ActionOrigin locates a violation within one gate binding. Zero is a
// valid ordinal, so an absent ordinal must be distinguishable from zero.
type ActionOrigin struct {
	Gate      string `json:"gate"`
	Binding   *int   `json:"binding_index"`
	Violation *int   `json:"violation_index"`
}

func (o ActionOrigin) valid() bool {
	return strings.TrimSpace(o.Gate) != "" && o.Binding != nil && *o.Binding >= 0 && o.Violation != nil && *o.Violation >= 0
}

// SubjectDecision carries either a skip reason or a typed action.
type SubjectDecision struct {
	Subject     entity.Ref           `json:"subject"`
	Reason      string               `json:"reason,omitempty"`
	Kind        reconcile.ActionKind `json:"kind,omitempty"`
	Authority   result.Authority     `json:"authority,omitempty"`
	Evidence    string               `json:"evidence"`
	ProcessName string               `json:"process_name,omitempty"`
	Workflow    string               `json:"workflow,omitempty"`
}

// Shared pins evidence that must survive the completion of siblings.
// Scope binds the parent to its authorized store and workspace.
type ReconcileActionsResult struct {
	ReconcileActionsParams
	Actor   string            `json:"actor"`
	Shared  string            `json:"shared"`
	Origin  *ActionOrigin     `json:"origin,omitempty"`
	Scope   string            `json:"scope"`
	Members []SubjectDecision `json:"members"`
}

func DecodeReconcileActionsParams(raw json.RawMessage) (ReconcileActionsParams, error) {
	var p ReconcileActionsParams
	if err := DecodeParams(raw, &p, "reconcile_actions"); err != nil {
		return p, err
	}
	if !p.ObserveOnly || !validReconcileRef(p.Entity) || !ValidLifecycleDigest(p.DefinitionSHA256) ||
		strings.TrimSpace(p.Revision) == "" || strings.TrimSpace(p.Target) == "" ||
		p.Next != nil && (p.Next.From == "" || p.Next.To == "" || p.Next.From == p.Next.To) {
		return p, Error(CodeInvalidParams, "invalid action inquiry")
	}
	return p, nil
}

func DecodeReconcileActionsResult(raw json.RawMessage, p ReconcileActionsParams) (ReconcileActionsResult, error) {
	var r ReconcileActionsResult
	bad := &reconcile.Refusal{Reason: "snapshot_mismatch", Diagnostic: "refresh the action inquiry"}
	if jsonstrict.Decode(raw, &r) != nil || r.Identity != p.Identity || r.Target != p.Target ||
		!r.ObserveOnly || r.Members == nil || !ValidLifecycleDigest(r.Scope) ||
		strings.TrimSpace(r.Actor) == "" || !ValidLifecycleDigest(r.Shared) ||
		(r.Next == nil) != (p.Next == nil) || r.Next != nil && *r.Next != *p.Next {
		return r, bad
	}
	if o := r.Origin; o != nil && (p.Next == nil || !o.valid()) {
		return r, bad
	}
	seen := map[entity.Ref]bool{}
	for _, d := range r.Members {
		if !validReconcileRef(d.Subject) || seen[d.Subject] || !ValidLifecycleDigest(d.Evidence) {
			return r, bad
		}
		seen[d.Subject] = true
		if d.Reason != "" {
			if strings.TrimSpace(d.Reason) == "" || d.Kind != "" || d.Authority != "" || d.ProcessName != "" || d.Workflow != "" {
				return r, bad
			}
		} else if r.Origin == nil || d.Kind != reconcile.Dispatch || d.Authority != result.AuthorityAgent || strings.TrimSpace(d.ProcessName) == "" || !ValidLifecycleDigest(d.Workflow) {
			return r, bad
		}
	}
	return r, nil
}

// ReconcileCondition travels inside the signed reserve command.
type ReconcileCondition struct {
	Integration *ReconcileIntegration `json:"integration,omitempty"`
	Actor       string                `json:"actor"`
	Origin      ActionOrigin          `json:"origin"`
	Edge        reconcile.Edge        `json:"edge"`
	Identity    reconcile.Identity    `json:"identity"`
	Scope       string                `json:"scope"`
	Evidence    string                `json:"evidence"`
	Workflow    string                `json:"workflow"`
}
