package daemonproto

import (
	"encoding/json"
	"strings"

	"wefthq.dev/weft/core/executor"
)

const (
	MethodRunContinuationV1   = "run_continuation_v1"
	CapabilityRunContinuation = "daemon:run-continuation-v1"
	RunContinuationLabel      = "weft.run_continuation"
	ImportParked              = "import_parked"
)

// The scope and actor are comparisons against authenticated provider state.
type ContinuationIdentity struct {
	Version   int    `json:"version"`
	Operation string `json:"operation"`
	RequestID string `json:"request_id"`
	Scope     string `json:"scope"`
	Actor     string `json:"actor"`
}

// ContinuationSource contains no caller-selected filesystem locator.
type ContinuationSource struct {
	Owner       string                `json:"owner"`
	Store       string                `json:"store"`
	TaskID      string                `json:"task_id"`
	Fingerprint string                `json:"fingerprint"`
	Evidence    executor.ParkEvidence `json:"evidence"`
	Branch      string                `json:"branch"`
	Head        string                `json:"head"`
	Origin      string                `json:"origin"`
	Cursor      string                `json:"cursor"`
}

type ContinuationPlan struct {
	Source         ContinuationSource `json:"source"`
	Placement      string             `json:"placement"`
	Transfer       string             `json:"transfer"`
	SourceRevision uint64             `json:"source_revision,omitempty"`
	Visit          uint64             `json:"visit,omitempty"`
	SourceDigest   string             `json:"source_digest,omitempty"`
	SettingsDigest string             `json:"settings_digest"`
}

type ContinuationAuthorization struct {
	Reference   string `json:"reference"`
	Revision    uint64 `json:"revision"`
	Predecessor string `json:"predecessor"`
	PlanDigest  string `json:"plan_digest"`
}

type ContinuationBinding struct {
	Authorization   ContinuationAuthorization `json:"authorization"`
	RunID           string                    `json:"run_id"`
	Placement       string                    `json:"placement"`
	ProviderKey     string                    `json:"provider_key"`
	AdmissionDigest string                    `json:"admission_digest"`
}

// Arguments and Receipt remain opaque to the runner. The selected provider
// validates the tool contract and compares the verified input at commit.
type RunContinuationParams struct {
	ContinuationIdentity
	Arguments  json.RawMessage      `json:"arguments,omitempty"`
	Plan       *ContinuationPlan    `json:"plan,omitempty"`
	PlanDigest string               `json:"plan_digest,omitempty"`
	Binding    *ContinuationBinding `json:"binding,omitempty"`
}

type RunContinuationResult struct {
	ContinuationIdentity
	Source        *ContinuationSource        `json:"source,omitempty"`
	Placements    []string                   `json:"placements,omitempty"`
	Terminal      string                     `json:"terminal,omitempty"`
	Authorization *ContinuationAuthorization `json:"authorization,omitempty"`
	Receipt       json.RawMessage            `json:"receipt,omitempty"`
	Binding       *ContinuationBinding       `json:"binding,omitempty"`
	Decision      *executor.ResumeDecision   `json:"decision,omitempty"`
}

// Compare the original strict object with the DTO encoding. This rejects
// explicit null, missing required keys and even zero-valued extra union arms.
func exactContinuationObject(raw json.RawMessage, value any) bool {
	original, err := DispatchRequestDigest(raw)
	if err != nil {
		return false
	}
	encoded, err := json.Marshal(value)
	if err != nil {
		return false
	}
	digest, err := DispatchRequestDigest(encoded)
	return err == nil && digest == original
}

func continuationNames(names ...string) bool {
	for _, name := range names {
		if len(name) > 4096 || strings.TrimSpace(name) == "" || strings.ContainsRune(name, 0) {
			return false
		}
	}
	return true
}

func validDestination(name string) bool { return name == "adhoc" || name == "pool" }

func (s ContinuationSource) valid() bool {
	return continuationNames(s.Owner, s.Store, s.TaskID, s.Origin, s.Cursor) && ValidLifecycleDigest(s.Fingerprint) && s.Evidence.Valid() &&
		executor.ValidParkBranch(s.Branch, s.Evidence.BaseCommit, s.Head)
}

// ContinuationPlanDigest must be recomputed by the provider after checking the
// frozen source and admission. A matching digest alone never authorizes a run.
func ContinuationPlanDigest(p ContinuationPlan) (string, error) {
	staged := p.Source.Evidence.Mode == executor.ExecutionStaged && p.SourceRevision != 0 && p.Visit != 0 && ValidLifecycleDigest(p.SourceDigest) &&
		(p.Transfer == executor.ParkContext || p.Transfer == executor.ParkProvenance)
	legacy := p.Source.Evidence.Mode == executor.ExecutionLegacy && p.SourceRevision == 0 && p.Visit == 0 && p.SourceDigest == "" && p.Transfer == executor.ParkLegacy
	if !p.Source.valid() || !validDestination(p.Placement) || !ValidLifecycleDigest(p.SettingsDigest) || !staged && !legacy {
		return "", Error(CodeInvalidParams, "invalid continuation plan")
	}
	raw, err := json.Marshal(p)
	if err != nil {
		return "", err
	}
	return DispatchRequestDigest(raw)
}

func (a ContinuationAuthorization) valid() bool {
	return continuationNames(a.Reference, a.Predecessor) && a.Revision > 0 && ValidLifecycleDigest(a.PlanDigest)
}
func (b ContinuationBinding) valid() bool {
	return b.Authorization.valid() && continuationNames(b.RunID, b.ProviderKey) && b.RunID != b.Authorization.Predecessor && validDestination(b.Placement) && ValidLifecycleDigest(b.AdmissionDigest)
}

func opaqueObject(raw json.RawMessage) bool {
	_, err := DispatchRequestDigest(raw)
	return err == nil
}

func DecodeRunContinuationParams(raw json.RawMessage) (RunContinuationParams, error) {
	var p RunContinuationParams
	if len(raw) > 1<<20 || decodeNonNullPlacementObject(raw, &p) != nil {
		return p, Error(CodeInvalidParams, "invalid continuation request")
	}
	if p.Version == 1 && continuationNames(p.RequestID, p.Scope, p.Actor) && exactContinuationObject(raw, p) {
		switch p.Operation {
		case "inspect":
			if opaqueObject(p.Arguments) && p.Plan == nil && p.PlanDigest == "" && p.Binding == nil {
				return p, nil
			}
		case "commit":
			if p.Plan != nil && p.Binding == nil && opaqueObject(p.Arguments) {
				if digest, err := ContinuationPlanDigest(*p.Plan); err == nil && digest == p.PlanDigest {
					return p, nil
				}
			}
		case "bind", "inspect_bound":
			if p.Binding != nil && p.Binding.valid() && p.Plan == nil && p.PlanDigest == "" && p.Arguments == nil {
				return p, nil
			}
		}
	}
	return p, Error(CodeInvalidParams, "invalid continuation request shape")
}

func DecodeRunContinuationResult(raw json.RawMessage, p RunContinuationParams) (RunContinuationResult, error) {
	var r RunContinuationResult
	bad := Error(CodeInternal, "continuation response mismatch")
	if len(raw) > 1<<20 || decodeNonNullPlacementObject(raw, &r) != nil || !exactContinuationObject(raw, r) || r.Version != 1 || r.ContinuationIdentity != p.ContinuationIdentity {
		return r, bad
	}
	switch r.Operation {
	case "inspect":
		if r.Authorization != nil || r.Receipt != nil || r.Binding != nil || r.Decision != nil {
			return r, bad
		}
		if r.Terminal != "" {
			switch r.Terminal {
			case "answered", "cancelled", "unavailable":
				if r.Source == nil && r.Placements == nil {
					return r, nil
				}
			}
			return r, bad
		}
		if r.Source == nil || !r.Source.valid() || len(r.Placements) < 1 || len(r.Placements) > 2 {
			return r, bad
		}
		for i, v := range r.Placements {
			if !validDestination(v) || i == 1 && v == r.Placements[0] {
				return r, bad
			}
		}
		return r, nil
	case "commit":
		if p.Plan != nil && r.Authorization != nil && r.Authorization.valid() && r.Authorization.Predecessor == p.Plan.Source.Evidence.RunID && r.Authorization.PlanDigest == p.PlanDigest && opaqueObject(r.Receipt) && r.Source == nil && r.Placements == nil && r.Terminal == "" && r.Binding == nil && r.Decision == nil {
			return r, nil
		}
	case "bind", "inspect_bound":
		if r.Binding == nil || p.Binding == nil || *r.Binding != *p.Binding || !r.Binding.valid() || r.Source != nil || r.Placements != nil || r.Terminal != "" || r.Authorization != nil || r.Receipt != nil {
			return r, bad
		}
		if r.Operation == "bind" && r.Decision == nil {
			return r, nil
		}
		if d := r.Decision; r.Operation == "inspect_bound" && d != nil && continuationNames(d.ID, d.DecisionType) && strings.TrimSpace(d.Question) != "" && strings.TrimSpace(d.Answer) != "" {
			return r, nil
		}
	}
	return r, bad
}
