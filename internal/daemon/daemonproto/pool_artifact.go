package daemonproto

import (
	"wefthq.dev/weft/core/plugin/daemonproto"

	"encoding/json"
	"errors"
	"slices"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/jsonstrict"
)

// MethodWorkerArtifact sends one sealed artifact request for a pool
// acquisition. The provider serves it inside the acquisition's lease mutation;
// the request never names a source, store or author of its own.
const MethodWorkerArtifact = "worker_artifact"

// MethodWorkerArtifactInspect reads the exact committed receipt of a
// worker_artifact request, with the same parameters. It never invokes a hook
// and needs no active authority; it cannot revive a lost lease.
const MethodWorkerArtifactInspect = "worker_artifact_inspect"

// WorkerArtifactParams carries the exact acquisition and the sealed request.
type WorkerArtifactParams struct {
	daemonproto.WorkerExecutionBinding
	Version                 int             `json:"version"`
	ArtifactFeedbackVersion int             `json:"artifact_feedback_version,omitempty"`
	Request                 json.RawMessage `json:"request"`
}

// WorkerArtifactResult echoes the acquisition and carries exactly one of an
// acknowledgment or a typed definitive refusal whose effects were rolled back.
type WorkerArtifactResult struct {
	daemonproto.WorkerExecutionBinding
	Version int                   `json:"version"`
	Ack     *executor.ArtifactAck `json:"ack,omitempty"`
	Refusal string                `json:"refusal,omitempty"`
}

// DecodeWorkerArtifactParams validates the complete envelope, then the nested
// request with the shared artifact request decoder.
func DecodeWorkerArtifactParams(raw json.RawMessage) (WorkerArtifactParams, executor.ArtifactRequest, error) {
	var p WorkerArtifactParams
	if len(raw) > executor.MaxArtifactWireBytes {
		return p, executor.ArtifactRequest{}, executor.ArtifactFailure("ARTIFACT_TOO_LARGE", nil)
	}
	if err := DecodeParams(raw, &p, MethodWorkerArtifact); err != nil {
		return p, executor.ArtifactRequest{}, err
	}
	if p.Version != 1 || p.ArtifactFeedbackVersion < 0 || p.ArtifactFeedbackVersion > 1 || p.ExecutionID == "" || p.Lease == nil || p.Run == nil || p.Run.Validate() != nil || p.Run.Placement != "pool" || p.Run.Lease != *p.Lease || len(p.Request) == 0 {
		return p, executor.ArtifactRequest{}, daemonproto.Error(daemonproto.CodeInvalidParams, "worker_artifact requires v1 and an exact pool acquisition")
	}
	r, err := daemonproto.DecodeArtifactRequest(p.Request)
	if err != nil {
		return p, r, err
	}
	b := r.Binding
	if b.RunID != p.Run.RunID || b.Attempt != p.Run.Attempt || b.Generation != p.Run.Lease.Generation {
		return p, r, executor.ArtifactFailure("ARTIFACT_BINDING_INVALID", nil)
	}
	return p, r, nil
}

// DecodeWorkerArtifactResult validates the provider's answer to exactly p.
func DecodeWorkerArtifactResult(raw json.RawMessage, p WorkerArtifactParams, r executor.ArtifactRequest) (WorkerArtifactResult, error) {
	var result WorkerArtifactResult
	if err := jsonstrict.Decode(raw, &result, jsonstrict.WithMaxBytes(executor.MaxArtifactWireBytes), jsonstrict.WithMaxDepth(jsonstrict.CompatibleMaxDepth)); err != nil {
		return result, err
	}
	if err := validateWorkerRunJSON(raw); err != nil {
		return result, err
	}
	mismatch := executor.ArtifactFailure("ARTIFACT_ACK_MISMATCH", errors.New("worker_artifact acknowledgment mismatch"))
	if result.Version != 1 || result.ExecutionID != p.ExecutionID || result.Lease == nil || p.Lease == nil || *result.Lease != *p.Lease || result.Run == nil || p.Run == nil || !result.Run.Equal(*p.Run) || (result.Ack == nil) == (result.Refusal == "") {
		return result, mismatch
	}
	if result.Refusal != "" {
		if !slices.Contains(executor.ArtifactFailureReasons(), result.Refusal) {
			return result, mismatch
		}
		return result, nil
	}
	if (p.ArtifactFeedbackVersion == 0 && result.Ack.Findings != nil) || (p.ArtifactFeedbackVersion == 1 && result.Ack.Review == "revision_required" && len(result.Ack.Findings) == 0) {
		return result, mismatch
	}
	if err := executor.ValidateArtifactAck(r, *result.Ack); err != nil {
		return result, err
	}
	return result, nil
}

// WorkerArtifactInspectResult reports whether the exact request committed, and
// if so its recorded result.
type WorkerArtifactInspectResult struct {
	daemonproto.WorkerExecutionBinding
	Version int                   `json:"version"`
	Found   bool                  `json:"found"`
	Result  *WorkerArtifactResult `json:"result,omitempty"`
}

// DecodeWorkerArtifactInspectResult validates an inspection answer to exactly p;
// a found receipt passes the same checks as a direct result.
func DecodeWorkerArtifactInspectResult(raw json.RawMessage, p WorkerArtifactParams, r executor.ArtifactRequest) (WorkerArtifactInspectResult, error) {
	var result WorkerArtifactInspectResult
	if err := jsonstrict.Decode(raw, &result, jsonstrict.WithMaxBytes(executor.MaxArtifactWireBytes), jsonstrict.WithMaxDepth(jsonstrict.CompatibleMaxDepth)); err != nil {
		return result, err
	}
	if err := validateWorkerRunJSON(raw); err != nil {
		return result, err
	}
	mismatch := executor.ArtifactFailure("ARTIFACT_ACK_MISMATCH", errors.New("worker_artifact_inspect mismatch"))
	if result.Version != 1 || result.ExecutionID != p.ExecutionID || result.Lease == nil || p.Lease == nil || *result.Lease != *p.Lease || result.Run == nil || p.Run == nil || !result.Run.Equal(*p.Run) || result.Found != (result.Result != nil) {
		return result, mismatch
	}
	if !result.Found {
		return result, nil
	}
	// Validate the original nested frame: re-encoding would repair malformed
	// version framing before the acknowledgment decoder could refuse it.
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return result, err
	}
	_, err := DecodeWorkerArtifactResult(fields["result"], p, r)
	return result, err
}
