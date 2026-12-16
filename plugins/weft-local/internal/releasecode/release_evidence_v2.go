package releasecode

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"wefthq.dev/weft/core/jsonstrict"
	"wefthq.dev/weft/plugins/weft-local/internal/review"
)

// Version2 is the per-reviewer release evidence contract. A V1 row is never promoted.
const Version2 = 2

// Stored verdict values for a V2 per-reviewer row. They mirror the
// review_results.verdict whitelist.
const (
	DispositionStructural    = "structural_precondition_passed"
	DispositionApproved      = "approved"
	DispositionNeedsRevision = "needs_revision"
	DispositionRejected      = "rejected"
	DispositionUnable        = "unable_to_evaluate"

	// UncategorizedCategory is the stored category for a finding that declares
	// none. It is deliberately never eligible for a deferral.
	UncategorizedCategory = "uncategorized"
)

// Tuple is one stamped owning/provider identity. Every V2 row carries both the
// expected owner tuple and the actual provider tuple.
type Tuple struct {
	PluginID        string `json:"plugin_id"`
	DiscoverySource string `json:"discovery_source"`
	Component       string `json:"component"`
}

func (t Tuple) validate() error {
	if strings.TrimSpace(t.PluginID) == "" || strings.TrimSpace(t.Component) == "" {
		return errors.New("missing provider tuple identity")
	}
	switch t.DiscoverySource {
	case "project", "user", "installed", "embedded", "bundled":
		return nil
	default:
		return errors.New("invalid provider source tier")
	}
}

// Adapter is the exact adapter provenance that produced the row.
type Adapter struct {
	Version      string `json:"adapter_version"`
	ConfigSHA256 string `json:"config_sha256"`
}

// Coverage records what a verdict proved. A structural pass carries positive
// applicable counts equal to its completed counts; a judged verdict proves no
// counts and is covered by the request digest instead.
type Coverage struct {
	Structural bool `json:"structural"`
	Applicable int  `json:"applicable"`
	Completed  int  `json:"completed"`
}

// EvidenceFinding is one ordered stored finding. An absent category is
// normalized to UncategorizedCategory before storage.
type EvidenceFinding struct {
	Severity       string `json:"severity"`
	File           string `json:"file"`
	Message        string `json:"message"`
	Category       string `json:"category"`
	Recommendation string `json:"recommendation,omitempty"`
	Line           int    `json:"line,omitempty"`
}

// EvidenceV2 is the per-reviewer release evidence stored on one taskless
// review_results row.
type EvidenceV2 struct {
	Version       int               `json:"evidence_version"`
	AttemptID     string            `json:"attempt_id"`
	Slot          string            `json:"slot"`
	ProjectID     string            `json:"project_id"`
	ReleaseID     string            `json:"release_id"`
	RequestSHA256 string            `json:"request_sha256"`
	PolicySHA256  string            `json:"policy_sha256"`
	Owner         Tuple             `json:"owner"`
	Provider      Tuple             `json:"provider"`
	Adapter       Adapter           `json:"adapter"`
	SubmittedBy   string            `json:"submitted_by,omitempty"`
	ReviewerID    string            `json:"reviewer_id"`
	ReviewerKind  string            `json:"reviewer_kind,omitempty"`
	Model         string            `json:"model"`
	TrustKind     string            `json:"trust_kind"`
	Summary       string            `json:"summary"`
	Disposition   string            `json:"disposition"`
	Complete      bool              `json:"complete"`
	Coverage      Coverage          `json:"coverage"`
	Reason        string            `json:"inability_reason,omitempty"`
	ReusedFrom    string            `json:"reused_from,omitempty"`
	Findings      []EvidenceFinding `json:"findings"`

	Checks []review.StructuralCheck `json:"checks,omitempty"`
}

// DecodeReviewEvidence parses a stored V2 row. It normalizes absent finding
// categories to uncategorized; it does not validate against a verdict.
func DecodeReviewEvidence(raw string) (EvidenceV2, error) {
	var e EvidenceV2
	if err := jsonstrict.Decode([]byte(raw), &e); err != nil {
		return e, err
	}
	e.Normalize()
	return e, nil
}

// Normalize stores an absent finding category as uncategorized and keeps the
// findings array non-null.
func (e *EvidenceV2) Normalize() {
	if e.Findings == nil {
		e.Findings = []EvidenceFinding{}
	}
	for i := range e.Findings {
		if strings.TrimSpace(e.Findings[i].Category) == "" {
			e.Findings[i].Category = UncategorizedCategory
		}
	}
}

// Validate checks the V2 row against its scope and the verdict column it was
// stored beside. An inability may lack a verified identity or model and never
// carries findings; every terminal verdict requires a complete, identified
// evaluation. A V1 row is never accepted.
func (e EvidenceV2) Validate(project, release, verdict string) error {
	if e.Version != Version2 {
		return fmt.Errorf("unsupported evidence version %d", e.Version)
	}
	if e.ProjectID != project || e.ReleaseID != release || strings.TrimSpace(e.AttemptID) == "" || strings.TrimSpace(e.Slot) == "" {
		return errors.New("code review scope/attempt mismatch")
	}
	if !validHex(e.RequestSHA256, 64) || !validHex(e.PolicySHA256, 64) {
		return errors.New("missing request or policy digest")
	}
	if err := e.Owner.validate(); err != nil {
		return err
	}
	if err := e.Provider.validate(); err != nil {
		return err
	}
	if strings.TrimSpace(e.Adapter.Version) == "" || !validHex(e.Adapter.ConfigSHA256, 64) {
		return errors.New("missing adapter provenance")
	}

	switch e.Disposition {
	case DispositionUnable:
		if e.Complete {
			return errors.New("an inability cannot be complete")
		}
		if strings.TrimSpace(e.Reason) == "" {
			return errors.New("an inability requires a reason")
		}
		if len(e.Findings) != 0 {
			return errors.New("an inability carries no findings")
		}
		if e.Coverage.Structural || e.Coverage.Applicable != 0 || e.Coverage.Completed != 0 {
			return errors.New("an inability carries no coverage")
		}
		if e.ReusedFrom != "" {
			return errors.New("an inability cannot reuse a result")
		}
		return checkStoredVerdict(e.Disposition, verdict)
	case DispositionStructural, DispositionApproved, DispositionNeedsRevision, DispositionRejected:
		if !e.Complete {
			return errors.New("incomplete code review evaluation")
		}
		if strings.TrimSpace(e.Summary) == "" || strings.TrimSpace(e.ReviewerID) == "" {
			return errors.New("missing summary or reviewer identity")
		}
		if err := checkTrust(e.TrustKind, e.Disposition, e.Model); err != nil {
			return err
		}
		if !validReusedFrom(e.ReusedFrom) {
			return errors.New("invalid reused result reference")
		}
		if err := e.checkCoverage(); err != nil {
			return err
		}
		if err := e.validateFindings(); err != nil {
			return err
		}
		return checkStoredVerdict(e.Disposition, verdict)
	default:
		return fmt.Errorf("unknown disposition value %q", e.Disposition)
	}
}

// checkCoverage applies the coverage rule for the reviewer's trust kind. A
// deterministic reviewer carries completed structural counts for its pass or
// either refusal; a judged reviewer proves no counts and is covered by the
// acknowledged request digest.
func (e EvidenceV2) checkCoverage() error {
	if e.TrustKind == "deterministic" {
		if !e.Coverage.Structural || e.Coverage.Applicable <= 0 || e.Coverage.Completed != e.Coverage.Applicable {
			return errors.New("incomplete structural coverage")
		}
		return nil
	}
	if e.Coverage.Structural || e.Coverage.Applicable != 0 || e.Coverage.Completed != 0 {
		return errors.New("judged coverage is the acknowledged request digest")
	}
	return nil
}

// validReusedFrom accepts an absent reference or a non-empty, trimmed one.
func validReusedFrom(ref string) bool {
	return ref == "" || strings.TrimSpace(ref) == ref
}

func (e EvidenceV2) validateFindings() error {
	for i, f := range e.Findings {
		switch strings.ToUpper(strings.TrimSpace(f.Severity)) {
		case "CRITICAL", "HIGH", "MEDIUM", "LOW", "INFO":
		default:
			return fmt.Errorf("finding %d has unknown severity %q", i+1, f.Severity)
		}
		if strings.TrimSpace(f.File) == "" || strings.TrimSpace(f.Message) == "" {
			return fmt.Errorf("finding %d must name a file and message", i+1)
		}
		if f.Line < 0 {
			return fmt.Errorf("finding %d has a negative line", i+1)
		}
	}
	return nil
}

// checkStoredVerdict checks the review_results.verdict column against the
// disposition. An inability stores unable_to_evaluate; a terminal verdict
// stores its own value.
func checkStoredVerdict(disposition, verdict string) error {
	if verdict == "" {
		return nil
	}
	if disposition != verdict {
		return fmt.Errorf("stored verdict %q differs from disposition %q", verdict, disposition)
	}
	return nil
}

func checkTrust(trust, disposition, model string) error {
	switch trust {
	case "deterministic":
		if model != "" {
			return errors.New("a rule-based reviewer has no model")
		}
		switch disposition {
		case DispositionStructural, DispositionNeedsRevision, DispositionRejected:
			return nil
		default:
			return errors.New("a deterministic reviewer cannot approve")
		}
	case "external", "human":
		if disposition == DispositionStructural {
			return errors.New("structural disposition requires deterministic trust")
		}
		return nil
	default:
		return errors.New("invalid reviewer trust kind")
	}
}

// EvidenceFindingRef is the reviewer-specific reference
// v2:<slot>:<attempt>:<FindingRef>, recomputable for each admission including
// reused results. It embeds the existing result-bound FindingRef so historical
// inner references stay stable.
func EvidenceFindingRef(slot, attemptID, resultID string, index int, object json.RawMessage) (string, error) {
	if strings.TrimSpace(slot) == "" || strings.TrimSpace(attemptID) == "" {
		return "", errors.New("missing slot or attempt")
	}
	if strings.TrimSpace(resultID) == "" {
		return "", errors.New("missing result identity")
	}
	if index < 1 {
		return "", errors.New("finding index must be one-based")
	}
	ref, err := FindingRef(resultID, index, object)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("v2:%s:%s:%s", slot, attemptID, ref), nil
}
