package releasecode

import (
	"errors"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/jsonstrict"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/transport"
)

// TaskRequest extends a static review with the provider and repository that
// issued it. The input digest covers the entire serialized static evidence.
type TaskRequest struct {
	Version      int                          `json:"version"`
	TaskID       string                       `json:"task_id"`
	Repository   string                       `json:"repository"`
	Owner        transport.CapabilityProvider `json:"owner"`
	PolicyDigest string                       `json:"policy_digest"`
}

// TaskRun identifies the signed terminal effect. A completion binds its
// history row. A review stop binds the parked revision instead.
type TaskRun struct {
	PauseRevision string                       `json:"pause_revision,omitempty"`
	Reason        string                       `json:"stop_reason,omitempty"`
	Gate          string                       `json:"requesting_gate,omitempty"`
	HistoryID     string                       `json:"history_id"`
	RunID         string                       `json:"run_id"`
	Attempt       uint64                       `json:"attempt"`
	OperationID   string                       `json:"operation_id"`
	Scope         daemonproto.AdhocEffectScope `json:"owner_scope"`
	Actor         string                       `json:"implementing_actor"`
	Ref           string                       `json:"source_ref"`
}

type TaskAttestation struct {
	TaskRun
	StaticReviewID  string `json:"static_review_id"`
	StaticAttemptID string `json:"static_attempt_id"`
	InputID         string `json:"input_id"`
	PolicyDigest    string `json:"policy_digest"`
	ReviewerKind    string `json:"reviewer_kind"`
	Model           string `json:"model,omitempty"`
	SubmittedBy     string `json:"submitted_by"`
	Verdict         string `json:"verdict"`
	FindingsDigest  string `json:"findings_digest"`
}

// TaskAttestationV1 carries the original envelope. Version 2 uses a pause
// binding and requires a human judgment.
// Consumers must first validate the linked prerequisite and run binding.
type TaskAttestationV1 struct {
	Version     int             `json:"task_attestation_version"`
	Review      TaskEvidence    `json:"review"`
	Attestation TaskAttestation `json:"attestation"`
}

func DecodeTaskAttestation(raw string) (TaskAttestationV1, error) {
	var e TaskAttestationV1
	if err := jsonstrict.Decode([]byte(raw), &e); err != nil {
		return e, err
	}
	a := e.Attestation
	valid := e.Version == 1 && a.PauseRevision == "" && a.Reason == "" && a.Gate == ""
	if e.Version == 2 {
		valid = a.PauseRevision != "" && a.HistoryID == "" && a.Reason == executor.EscalationReasonHumanReviewRequest && a.ReviewerKind == "human"
	}
	if !valid || e.Review.Request == nil || e.Review.Request.Version != 1 || e.Attestation.StaticReviewID == "" {
		return e, errors.New("incomplete or unsupported task attestation")
	}
	return e, nil
}
