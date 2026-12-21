package daemonproto

import (
	"strings"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/jsonstrict"
	"wefthq.dev/weft/core/reconcile"
	"wefthq.dev/weft/core/result"
)

const (
	CapabilityReconcileRuntime = "daemon:reconcile-runtime-v1"
	MethodReconcileRuntime     = "reconcile_runtime_v1"
)

type ReconcileRuntimeParams struct {
	reconcile.Identity
	ObserveOnly bool `json:"observe_only"`
}

// ReconcileRuntimeResult describes only runs applicable to this authorized subject.
// RuntimeRevision covers membership, authority, settlement and advice.
type ReconcileRuntimeResult struct {
	reconcile.Identity
	ProcessOrigin   string           `json:"process_origin"`
	Applicability   string           `json:"applicability"`
	RuntimeRevision string           `json:"runtime_revision"`
	Owner           string           `json:"owner,omitempty"`
	Store           string           `json:"store,omitempty"`
	Subject         string           `json:"subject,omitempty"`
	Runs            []RunExpectation `json:"runs"`
}

// RunExpectation names one applicable admission. Authority selects the index
// for an expected run (journal or provider), never the lease authority.
// PoolLease is the provider's disposition at its own observation time.
type RunExpectation struct {
	RunID         string                    `json:"run_id"`
	Placement     string                    `json:"placement"`
	Phase         string                    `json:"phase"`
	Authority     string                    `json:"authority"`
	Mode          string                    `json:"mode"`
	Attempt       uint64                    `json:"attempt,omitempty"`
	Generation    string                    `json:"generation,omitempty"`
	ExecutionID   string                    `json:"execution_id,omitempty"`
	LeaseRequired *bool                     `json:"lease_required"`
	PoolLease     string                    `json:"pool_lease,omitempty"`
	Settlement    string                    `json:"settlement,omitempty"`
	Park          *ContinuationSource       `json:"park,omitempty"`
	Remedies      map[string]*result.Remedy `json:"remedies,omitempty"`
}

func DecodeReconcileRuntimeParams(raw []byte) (ReconcileRuntimeParams, error) {
	var p ReconcileRuntimeParams
	if err := DecodeParams(raw, &p, MethodReconcileRuntime); err != nil {
		return p, err
	}
	if !p.ObserveOnly || !validReconcileRef(p.Entity) || strings.TrimSpace(p.Revision) == "" || !ValidLifecycleDigest(p.DefinitionSHA256) {
		return p, Error(CodeInvalidParams, "invalid runtime observation")
	}
	return p, nil
}

func DecodeReconcileRuntimeResult(raw []byte, p ReconcileRuntimeParams) (ReconcileRuntimeResult, error) {
	var r ReconcileRuntimeResult
	if err := jsonstrict.Decode(raw, &r); err != nil {
		return r, err
	}
	if r.Identity != p.Identity {
		return r, &reconcile.Refusal{Reason: "snapshot_mismatch", Diagnostic: "refresh the runtime observation"}
	}
	invalid := Error(CodeInternal, "incomplete runtime observation")
	if strings.TrimSpace(r.RuntimeRevision) == "" || r.Runs == nil || (r.ProcessOrigin != "fixed" && r.ProcessOrigin != "dispatch") {
		return r, invalid
	}
	switch r.Applicability {
	case "none", "unavailable":
		if len(r.Runs) != 0 {
			return r, invalid
		}
	case "runs":
		if len(r.Runs) == 0 || strings.TrimSpace(r.Owner) == "" || strings.TrimSpace(r.Store) == "" || strings.TrimSpace(r.Subject) == "" {
			return r, invalid
		}
	default:
		return r, invalid
	}
	seen := map[string]bool{}
	for _, v := range r.Runs {
		if strings.TrimSpace(v.RunID) == "" || seen[v.RunID] || v.LeaseRequired == nil {
			return r, invalid
		}
		seen[v.RunID] = true
	}
	return r, nil
}

// Consistent checks one expectation separately so a malformed acquisition
// cannot suppress findings for independent runs.
func (v RunExpectation) Consistent() bool {
	if v.LeaseRequired == nil || *v.LeaseRequired != (v.Phase == "in_flight") || (v.Phase == "parked") != (v.Park != nil) {
		return false
	}
	if v.Authority != "journal" && !(v.Authority == "provider" && v.Placement == "pool") {
		return false
	}
	if !validDestination(v.Placement) || v.Placement == "adhoc" && v.PoolLease != "" {
		return false
	}
	if v.PoolLease != "" && !*v.LeaseRequired {
		return false
	}
	switch v.Phase {
	case "queued", "undispatched", "consumed", "superseded", "released", "terminal":
		return v.Settlement == "" || v.Settlement == "confirmed"
	case "missing":
		return v.Authority == "provider" && v.Settlement == ""
	case "expected":
		return v.Authority == "journal" && v.Settlement == ""
	}
	if v.Attempt == 0 || strings.TrimSpace(v.ExecutionID) == "" || strings.TrimSpace(v.Generation) == "" {
		return false
	}
	if v.Mode != string(executor.ExecutionStaged) && v.Mode != string(executor.ExecutionLegacy) {
		return false
	}
	switch v.Phase {
	case "parked":
		return v.Settlement == "confirmed" && v.Park.valid()
	case "settling":
		return v.Settlement == "outstanding" || v.Settlement == "confirmed"
	case "in_flight":
		if v.Settlement != "" {
			return false
		}
		if v.Placement == "adhoc" {
			return true
		}
		switch v.PoolLease {
		case "expired", "fenced", "missing", "live", "released":
			return true
		}
	}
	return false
}
