package daemonproto

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/jsonstrict"
)

const (
	MethodWorkerReleaseHold              = "worker_release_hold"
	ErrorKindProcessHoldConflict         = "process_hold_conflict"
	ErrorKindProcessHoldOperatorRequired = "process_hold_operator_required"
)

// WorkerReleaseHoldParams describes one explicit operator intent. Actor identity
// is obtained by the provider from authentication, never from this request.
type WorkerReleaseHoldParams struct {
	HoldID               string `json:"hold_id"`
	ExpectedHoldRevision uint64 `json:"expected_hold_revision"`
	OperationID          string `json:"operation_id"`
	Reason               string `json:"reason"`
}

type WorkerReleaseHoldResult struct {
	Audit    WorkerHoldReleaseAudit `json:"audit"`
	Replayed bool                   `json:"replayed"`
}

// WorkerHoldReleaseAudit is an immutable receipt, not process-drain proof.
type WorkerHoldReleaseAudit struct {
	AuditID               string                    `json:"audit_id"`
	OperationID           string                    `json:"operation_id"`
	Provider              string                    `json:"provider"`
	WorkerID              string                    `json:"worker_id"`
	HoldID                string                    `json:"hold_id"`
	ExpectedHoldRevision  uint64                    `json:"expected_hold_revision"`
	ResultingHoldRevision uint64                    `json:"resulting_hold_revision"`
	Actor                 string                    `json:"actor"`
	ActorSource           string                    `json:"actor_source"`
	Reason                string                    `json:"reason"`
	RecordedAt            time.Time                 `json:"recorded_at"`
	TaskID                string                    `json:"task_id"`
	RunID                 string                    `json:"run_id,omitempty"`
	ExecutionID           string                    `json:"execution_id,omitempty"`
	LeaseID               string                    `json:"lease_id"`
	Disposition           string                    `json:"disposition"`
	QueueEffect           string                    `json:"queue_effect"`
	Snapshot              WorkerHoldReleaseSnapshot `json:"snapshot"`
	SnapshotDigest        string                    `json:"snapshot_digest"`
}

// WorkerHoldReleaseSnapshot distinguishes capture time from observation time.
// A provider cannot substitute its own census for one of a remote engine host.
type WorkerHoldReleaseSnapshot struct {
	CapturedAt         time.Time    `json:"captured_at"`
	RetainedObservedAt *time.Time   `json:"retained_observed_at,omitempty"`
	ProcessDrain       ProcessDrain `json:"process_drain"`
	FreshCensusState   string       `json:"fresh_census_state"`
	UnavailableReason  string       `json:"unavailable_reason"`
}

// decodeProcessHoldObject retains strict shape validation and requires actual,
// non-null members, including false booleans that a zero-value check cannot see.
// Its error rendering never incorporates arbitrary request/provider values.
func decodeProcessHoldObject(raw json.RawMessage, out any, required ...string) (map[string]json.RawMessage, error) {
	if err := jsonstrict.Decode(raw, out, jsonstrict.WithMaxDepth(jsonstrict.CompatibleMaxDepth), jsonstrict.WithMaxBytes(jsonstrict.OpenMaxBytes)); err != nil {
		return nil, errors.New("invalid process-hold payload")
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil || fields == nil {
		return nil, errors.New("process-hold payload must be an object")
	}
	for _, value := range fields {
		if bytes.Equal(bytes.TrimSpace(value), []byte("null")) {
			return nil, errors.New("null process-hold member")
		}
	}
	for _, key := range required {
		if _, ok := fields[key]; !ok {
			return nil, errors.New("missing process-hold member")
		}
	}
	return fields, nil
}

func processHoldLabel(s string) bool {
	return strings.TrimSpace(s) != "" && len(s) <= executor.FailureMessageLimit
}
func processHoldOperationID(s string) bool {
	id, err := uuid.Parse(s)
	return err == nil && id.String() == s
}
func processHoldReason(s string) bool {
	return strings.TrimSpace(s) != "" && len(s) <= executor.FailureMessageLimit
}
func processHoldDigest(s string) bool {
	b, err := hex.DecodeString(s)
	return err == nil && len(b) == sha256.Size && hex.EncodeToString(b) == s
}
func processHoldReleasableRevision(r uint64) bool {
	return r > 0 && r < math.MaxInt64
}

func DecodeWorkerReleaseHoldParams(raw json.RawMessage) (WorkerReleaseHoldParams, error) {
	var p WorkerReleaseHoldParams
	if _, err := decodeProcessHoldObject(raw, &p, "hold_id", "expected_hold_revision", "operation_id", "reason"); err != nil {
		return p, err
	}
	if !processHoldLabel(p.HoldID) || !processHoldReleasableRevision(p.ExpectedHoldRevision) || !processHoldOperationID(p.OperationID) || !processHoldReason(p.Reason) {
		return p, errors.New("invalid process-hold release intent")
	}
	return p, nil
}

func DecodeWorkerHoldReleaseSnapshot(raw json.RawMessage) (WorkerHoldReleaseSnapshot, error) {
	var s WorkerHoldReleaseSnapshot
	fields, err := decodeProcessHoldObject(raw, &s, "captured_at", "process_drain", "fresh_census_state", "unavailable_reason")
	if err != nil {
		return s, err
	}
	if s.CapturedAt.IsZero() || s.RetainedObservedAt != nil && s.RetainedObservedAt.IsZero() ||
		s.FreshCensusState != "unavailable" || s.UnavailableReason != "no_authenticated_engine_host_observer" {
		return s, errors.New("invalid process-hold release snapshot")
	}
	drain, err := DecodeProcessDrain(fields["process_drain"])
	if err != nil || drain.State != "unknown" {
		return s, errors.New("release snapshot must retain unproven drain")
	}
	s.ProcessDrain = drain
	return s, nil
}

// WorkerHoldReleaseSnapshotDigest hashes the canonical typed JSON snapshot.
// Both ends verify the exact immutable retained snapshot, not a fresh census.
func WorkerHoldReleaseSnapshotDigest(s WorkerHoldReleaseSnapshot) (string, error) {
	raw, err := json.Marshal(s)
	if err != nil {
		return "", errors.New("invalid process-hold snapshot encoding")
	}
	if _, err := DecodeWorkerHoldReleaseSnapshot(raw); err != nil {
		return "", err
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:]), nil
}

func DecodeWorkerHoldReleaseAudit(raw json.RawMessage) (WorkerHoldReleaseAudit, error) {
	var a WorkerHoldReleaseAudit
	fields, err := decodeProcessHoldObject(raw, &a, "audit_id", "operation_id", "provider", "worker_id", "hold_id", "expected_hold_revision", "resulting_hold_revision", "actor", "actor_source", "reason", "recorded_at", "task_id", "lease_id", "disposition", "queue_effect", "snapshot", "snapshot_digest")
	if err != nil {
		return a, err
	}
	for _, s := range []string{a.AuditID, a.Provider, a.WorkerID, a.HoldID, a.Actor, a.TaskID} {
		if !processHoldLabel(s) {
			return a, errors.New("missing process-hold audit identity")
		}
	}
	if !processHoldOperationID(a.OperationID) || !processHoldReleasableRevision(a.ExpectedHoldRevision) ||
		a.ResultingHoldRevision != a.ExpectedHoldRevision+1 || !processHoldReason(a.Reason) ||
		!processHoldDigest(a.LeaseID) || a.RecordedAt.IsZero() || a.Disposition != "operator_released_unproven" {
		return a, errors.New("invalid process-hold release audit")
	}
	switch a.ActorSource {
	case "local_os_project_owner":
		if !strings.HasPrefix(a.Actor, "uid:") {
			return a, errors.New("invalid local process-hold actor")
		}
		uid, err := strconv.ParseUint(strings.TrimPrefix(a.Actor, "uid:"), 10, 64)
		if err != nil || "uid:"+strconv.FormatUint(uid, 10) != a.Actor {
			return a, errors.New("invalid local process-hold actor")
		}
	case "authenticated_operator":
	default:
		return a, errors.New("invalid process-hold actor source")
	}
	switch a.QueueEffect {
	case "requeued", "not_runnable", "still_held":
	default:
		return a, errors.New("invalid process-hold queue effect")
	}
	snapshot, err := DecodeWorkerHoldReleaseSnapshot(fields["snapshot"])
	if err != nil {
		return a, err
	}
	if snapshot.CapturedAt.After(a.RecordedAt) {
		return a, errors.New("process-hold snapshot follows audit")
	}
	digest, err := WorkerHoldReleaseSnapshotDigest(snapshot)
	if err != nil || !processHoldDigest(a.SnapshotDigest) || digest != a.SnapshotDigest {
		return a, errors.New("process-hold snapshot digest mismatch")
	}
	a.Snapshot = snapshot
	return a, nil
}

func DecodeWorkerReleaseHoldResult(raw json.RawMessage) (WorkerReleaseHoldResult, error) {
	var r WorkerReleaseHoldResult
	fields, err := decodeProcessHoldObject(raw, &r, "audit", "replayed")
	if err != nil {
		return r, err
	}
	a, err := DecodeWorkerHoldReleaseAudit(fields["audit"])
	if err != nil {
		return r, err
	}
	r.Audit = a
	return r, nil
}
