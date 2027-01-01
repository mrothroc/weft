package executor

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"unicode/utf8"
	"wefthq.dev/weft/core/process"
)

const MaxArtifactBytes = 64 * 1024
const MaxArtifactBundleBytes = 192 * 1024
const MaxArtifactWireBytes = 768 * 1024

// ArtifactReviewRequest carries only the display fields of a confirmed
// publication refusal. SessionID is a public reference.
type ArtifactReviewRequest struct {
	Question  string
	Options   []string
	SessionID string
}

func (*ArtifactReviewRequest) Error() string { return "artifact review requires a human decision" }

// ArtifactVerdictRefusal is the cause of an invalid verdict error only after
// the provider refusal and its journal entry have both been confirmed.
type ArtifactVerdictRefusal struct {
	Message string
	Rewrite bool
}

func (e *ArtifactVerdictRefusal) Error() string { return e.Message }

type ArtifactError struct {
	Reason string
	Err    error
}

func (e *ArtifactError) Error() string {
	if e.Err == nil {
		return e.Reason
	}
	return fmt.Sprintf("%s: %v", e.Reason, e.Err)
}
func (e *ArtifactError) Unwrap() error      { return e.Err }
func (e *ArtifactError) ReasonCode() string { return e.Reason }

type ArtifactRecoveryError struct {
	Err          error
	OperationKey string
	Receipt      *ArtifactAck
}

func (e *ArtifactRecoveryError) Error() string       { return "artifact recovery required: " + e.Err.Error() }
func (e *ArtifactRecoveryError) Unwrap() error       { return e.Err }
func ArtifactFailure(reason string, err error) error { return &ArtifactError{Reason: reason, Err: err} }

type ArtifactFile struct {
	Name      string `json:"name"`
	Path      string `json:"path"`
	MediaType string `json:"media_type,omitempty"`
	Content   []byte `json:"content"`
	Digest    string `json:"digest"`
}
type ArtifactBinding struct {
	RunID          string `json:"run_id"`
	Attempt        uint64 `json:"attempt"`
	Generation     string `json:"generation"`
	TaskRef        string `json:"task_ref"`
	Actor          string `json:"actor"`
	WorkflowDigest string `json:"workflow_digest"`
	Stage          string `json:"stage"`
	Visit          uint64 `json:"visit"`
}
type ArtifactRequest struct {
	Inputs           []ArtifactInput          `json:"inputs,omitempty"`
	Version          int                      `json:"version"`
	Phase            string                   `json:"phase"`
	Hook             process.ArtifactHook     `json:"hook"`
	Binding          ArtifactBinding          `json:"binding"`
	Outputs          []process.OutputArtifact `json:"outputs,omitempty"`
	Files            []ArtifactFile           `json:"files,omitempty"`
	ExpectedRevision string                   `json:"expected_revision,omitempty"`
	StoredRef        string                   `json:"stored_ref,omitempty"`
	OperationKey     string                   `json:"operation_key"`
	InputDigest      string                   `json:"input_digest"`
}

// ArtifactFinding is opaque review data; core does not interpret severity or
// category. Text is preserved verbatim through the common revision channel.
type ArtifactFinding struct {
	Severity       string `json:"severity"`
	Message        string `json:"message"`
	Category       string `json:"category,omitempty"`
	Recommendation string `json:"recommendation,omitempty"`
	RuleID         string `json:"rule_id,omitempty"`
	TargetAnchor   string `json:"target_anchor,omitempty"`
}

const MaxArtifactFindings = 128
const MaxArtifactFindingTextBytes = 16 * 1024

type ArtifactAck struct {
	Findings              []ArtifactFinding `json:"findings,omitempty"`
	NextState             string            `json:"next_state,omitempty"`
	Version               int               `json:"version"`
	Phase                 string            `json:"phase"`
	Binding               ArtifactBinding   `json:"binding"`
	OperationKey          string            `json:"operation_key"`
	InputDigest           string            `json:"input_digest"`
	StoredRef             string            `json:"stored_ref,omitempty"`
	Revision              string            `json:"revision,omitempty"`
	LifecycleAcknowledged bool              `json:"lifecycle_acknowledged"`
	LifecycleSatisfied    bool              `json:"lifecycle_satisfied"`
	Receipt               string            `json:"receipt,omitempty"`
	Review                string            `json:"review,omitempty"`
	Feedback              []string          `json:"feedback,omitempty"`
	Files                 []ArtifactFile    `json:"files,omitempty"`
}

// ArtifactHooks belongs to the selected plugin owner. Core interprets only the
// envelope and acknowledgment; content and lifecycle policy remain opaque.
type ArtifactHooks interface {
	Contract(context.Context) error
	Invoke(context.Context, ArtifactRequest) (ArtifactAck, error)
}
type ArtifactStageOutput struct {
	Hook       process.ArtifactHook `json:"hook,omitempty"`
	Inputs     []ArtifactInput      `json:"inputs,omitempty"`
	EngineData any                  `json:"engine_data,omitempty"`
	Receipt    ArtifactAck          `json:"artifact_receipt"`
}

func ArtifactDigest(v any) string {
	raw, _ := json.Marshal(v)
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}
func SealArtifactRequest(r *ArtifactRequest) {
	r.InputDigest = ""
	r.OperationKey = ""
	r.OperationKey = ArtifactDigest(struct {
		Binding        ArtifactBinding
		Handler, Phase string
	}{r.Binding, r.Hook.Handler, r.Phase})
	r.InputDigest = ArtifactDigest(*r)
}
func ValidateArtifactAck(r ArtifactRequest, a ArtifactAck) error {
	if err := ValidateArtifactFindings(a); err != nil {
		return err
	}
	if a.NextState != "" && (r.Phase != "publish" || a.Review != "revision_required") {
		return ArtifactFailure("ARTIFACT_ACK_MISMATCH", nil)
	}
	raw, err := json.Marshal(a)
	if err != nil || len(raw) > MaxArtifactWireBytes {
		return ArtifactFailure("ARTIFACT_TOO_LARGE", err)
	}
	if r.Phase != "read" && len(a.Files) > 0 {
		return ArtifactFailure("ARTIFACT_ACK_MISMATCH", fmt.Errorf("unexpected content in publication acknowledgment"))
	}
	if r.Phase == "prepare" && ((a.StoredRef == "") != (a.Revision == "")) {
		return ArtifactFailure("ARTIFACT_ACK_MISMATCH", fmt.Errorf("incomplete revision expectation"))
	}

	if a.Version != 1 || a.Phase != r.Phase || a.Binding != r.Binding || a.OperationKey != r.OperationKey || a.InputDigest != r.InputDigest {
		return ArtifactFailure("ARTIFACT_ACK_MISMATCH", fmt.Errorf("acknowledgment binding differs"))
	}
	if r.Phase == "publish" && a.Review != "pending" && a.Review != "approved" && a.Review != "revision_required" {
		return ArtifactFailure("ARTIFACT_ACK_MISMATCH", fmt.Errorf("explicit review outcome required"))
	}
	if r.Phase == "publish" && (a.StoredRef == "" || a.Revision == "" || !a.LifecycleAcknowledged || !a.LifecycleSatisfied || a.Receipt == "") {
		return ArtifactFailure("ARTIFACT_ACK_MISMATCH", fmt.Errorf("missing explicit durable lifecycle acknowledgment"))
	}
	if r.Phase == "read" && (a.StoredRef != r.StoredRef || a.Revision != r.ExpectedRevision || len(a.Files) == 0) {
		return ArtifactFailure("ARTIFACT_ACK_MISMATCH", fmt.Errorf("stored revision differs"))
	}
	return nil
}

// ArtifactFailureReasons defines the stable failure vocabulary carried by hooks.
func ArtifactFailureReasons() []string {
	return []string{"ARTIFACT_VERDICT_INVALID", "ARTIFACT_STAGE_POLICY_UNAVAILABLE", "ARTIFACT_MISSING", "ARTIFACT_EMPTY", "ARTIFACT_DECLARATION_INVALID", "ARTIFACT_PATH_INVALID", "ARTIFACT_PATH_UNSAFE", "ARTIFACT_TOO_LARGE", "ARTIFACT_NOT_REGULAR", "ARTIFACT_MALFORMED", "ARTIFACT_CHANGED", "ARTIFACT_READ_FAILED", "ARTIFACT_PLATFORM_UNSUPPORTED", "ARTIFACT_BINDING_INVALID", "ARTIFACT_IDENTITY_MISMATCH", "ARTIFACT_REVISION_CONFLICT", "ARTIFACT_HOOK_UNAVAILABLE", "ARTIFACT_HOOK_VERSION_UNSUPPORTED", "ARTIFACT_HOOK_FAILED", "ARTIFACT_LIFECYCLE_REFUSED", "ARTIFACT_ACK_MISMATCH", "ARTIFACT_HOOK_OUTCOME_UNKNOWN"}
}

func ArtifactHooksAvailable(h ArtifactHooks) bool {
	if h == nil {
		return false
	}
	value := reflect.ValueOf(h)
	return value.Kind() != reflect.Pointer || !value.IsNil()
}

// ValidateArtifactFindings accepts legacy message-only feedback, but never a
// malformed typed result or a contradictory legacy projection.
func ValidateArtifactFindings(a ArtifactAck) error {
	if len(a.Findings) > MaxArtifactFindings {
		return ArtifactFailure("ARTIFACT_TOO_LARGE", nil)
	}
	if a.Findings == nil {
		return nil
	}
	if a.Review == "revision_required" && len(a.Findings) == 0 {
		return ArtifactFailure("ARTIFACT_ACK_MISMATCH", nil)
	}
	if a.Feedback != nil && len(a.Feedback) != len(a.Findings) {
		return ArtifactFailure("ARTIFACT_ACK_MISMATCH", nil)
	}
	for i, finding := range a.Findings {
		if strings.TrimSpace(finding.Message) == "" || strings.TrimSpace(finding.Severity) == "" {
			return ArtifactFailure("ARTIFACT_ACK_MISMATCH", nil)
		}
		for _, value := range []string{finding.Severity, finding.Message, finding.Category, finding.Recommendation, finding.RuleID, finding.TargetAnchor} {
			if !utf8.ValidString(value) {
				return ArtifactFailure("ARTIFACT_ACK_MISMATCH", nil)
			}
			if len(value) > MaxArtifactFindingTextBytes {
				return ArtifactFailure("ARTIFACT_TOO_LARGE", nil)
			}
		}
		if a.Feedback != nil && a.Feedback[i] != finding.Message {
			return ArtifactFailure("ARTIFACT_ACK_MISMATCH", nil)
		}
	}
	return nil
}
