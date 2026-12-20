package daemonproto

import (
	"encoding/json"
	"strings"

	"wefthq.dev/weft/core/entity"
	"wefthq.dev/weft/core/jsonstrict"
	"wefthq.dev/weft/core/reconcile"
	"wefthq.dev/weft/core/result"
)

const (
	CapabilityReconcile        = "daemon:reconcile-v1"
	MethodReconcileSnapshot    = "reconcile_snapshot_v1"
	MethodReconcileObserveGate = "reconcile_observe_gate_v1"
)

type ReconcileSnapshotParams struct {
	Entity entity.Ref `json:"entity"`
}

type ReconcileObserveParams struct {
	reconcile.Observation
	ObserveOnly bool `json:"observe_only"`
}

type ReconcileObserveResult struct {
	reconcile.Observation
	Result result.Result `json:"result"`
}

func validReconcileRef(ref entity.Ref) bool {
	return strings.TrimSpace(string(ref.Kind)) != "" && strings.TrimSpace(ref.ID) != ""
}

func DecodeReconcileSnapshotParams(raw json.RawMessage) (ReconcileSnapshotParams, error) {
	var p ReconcileSnapshotParams
	if err := DecodeParams(raw, &p, "reconcile"); err != nil {
		return p, err
	}
	if !validReconcileRef(p.Entity) {
		return p, Error(CodeInvalidParams, "missing entity reference")
	}
	return p, nil
}

func DecodeReconcileSnapshotResult(raw json.RawMessage, p ReconcileSnapshotParams) (reconcile.Snapshot, error) {
	var s reconcile.Snapshot
	if err := jsonstrict.Decode(raw, &s); err != nil {
		return s, err
	}
	if s.Entity != p.Entity || strings.TrimSpace(s.Current) == "" || strings.TrimSpace(s.ProcessName) == "" || strings.TrimSpace(s.Revision) == "" || !ValidLifecycleDigest(s.DefinitionSHA256) || s.ProcessYAML == "" {
		return s, &reconcile.Refusal{Reason: "snapshot_mismatch", Diagnostic: "missing or mismatched snapshot identity"}
	}
	// Absent or null ordinals must never silently authorize occurrence zero.
	var presence struct {
		Bindings []struct {
			Index *int `json:"binding_index"`
		} `json:"bindings"`
	}
	if err := json.Unmarshal(raw, &presence); err != nil {
		return s, err
	}
	for i, d := range presence.Bindings {
		if d.Index == nil {
			s.Bindings[i].Mode = ""
		}
	}
	return s, nil
}

func DecodeReconcileObserveParams(raw json.RawMessage) (ReconcileObserveParams, error) {
	var p ReconcileObserveParams
	if err := DecodeParams(raw, &p, "reconcile"); err != nil {
		return p, err
	}
	var fields struct {
		Index *int `json:"binding_index"`
	}
	if json.Unmarshal(raw, &fields) != nil || fields.Index == nil || p.BindingIndex < 0 || !p.ObserveOnly || !validReconcileRef(p.Entity) ||
		!ValidLifecycleDigest(p.DefinitionSHA256) || strings.TrimSpace(p.Revision) == "" || p.From == "" || p.To == "" || p.From == p.To || p.Gate == "" {
		return p, Error(CodeInvalidParams, "invalid read-only observation request")
	}
	return p, nil
}

func DecodeReconcileObserveResult(raw json.RawMessage, p ReconcileObserveParams) (ReconcileObserveResult, error) {
	var r ReconcileObserveResult
	if err := jsonstrict.Decode(raw, &r); err != nil {
		return r, err
	}
	var fields struct {
		Index  *int                       `json:"binding_index"`
		Result map[string]json.RawMessage `json:"result"`
	}
	if err := json.Unmarshal(raw, &fields); err != nil {
		return r, err
	}
	if fields.Result == nil || r.Result.GateName == "" {
		return r, Error(CodeInternal, "missing observation result or gate")
	}
	if fields.Index == nil || r.Observation != p.Observation || r.Result.GateName != p.Gate {
		return r, &reconcile.Refusal{Reason: "snapshot_mismatch", Diagnostic: "gate response identity changed"}
	}
	for _, key := range []string{"passed", "not_applicable", "no_change_validated", "evaluation_skipped", "violation_annotations", "dispute_acknowledgements"} {
		v, ok := fields.Result[key]
		if (!ok && key == "passed") || string(v) == "null" {
			return r, Error(CodeInternal, "invalid observation field "+key)
		}
	}
	if !reconcile.ValidVerdict(r.Result) {
		return r, Error(CodeInternal, "invalid gate disposition")
	}
	return r, nil
}
