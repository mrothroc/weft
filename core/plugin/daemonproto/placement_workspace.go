package daemonproto

import (
	"context"
	"encoding/json"
	"regexp"
	"time"
)

// PlacementWorkspaceDeadline is measured from durable acceptance on the
// provider's clock. Exact replay does not extend it.
const PlacementWorkspaceDeadline = 30 * time.Minute

// WorkspaceUploadAuthority stages an archive for an existing accepted run.
// Implementations fence staging and expiry against the same accepted row.
type WorkspaceUploadAuthority interface {
	UploadWorkspace(context.Context, WorkspaceUploadRequest) (WorkspaceUploadReceipt, error)
}

type WorkspaceUploadRequest struct {
	PlacementTerminalReceiptParams
	TaskID        string `json:"task_id"`
	SourceRoot    string `json:"source_root"`
	SourceRef     string `json:"source_ref"`
	RequestDigest string `json:"request_digest"`
}

// WorkspaceUploadReceipt binds the common archive result to the accepted
// upload. Named receipts carry only an opaque reference and digest.
type WorkspaceUploadReceipt struct {
	WorkspaceUploadRequest
	WorkspaceUploadResult
}

type workspaceUploadReceiptWire struct {
	WorkspaceUploadRequest
	ArtifactRef string `json:"artifact_ref"`
	SHA256      string `json:"sha256"`
}

func (p WorkspaceUploadReceipt) MarshalJSON() ([]byte, error) {
	if len(p.ProviderOptions) != 0 || !opaquePlacementRefPattern.MatchString(p.ArtifactURI) || !ValidLifecycleDigest(p.SHA256) {
		return nil, invalidPlacementParams("invalid named workspace artifact")
	}
	return json.Marshal(workspaceUploadReceiptWire{p.WorkspaceUploadRequest, p.ArtifactURI, p.SHA256})
}

func (p *WorkspaceUploadReceipt) UnmarshalJSON(raw []byte) error {
	var wire workspaceUploadReceiptWire
	if err := decodeNonNullPlacementObject(raw, &wire); err != nil {
		return err
	}
	if !opaquePlacementRefPattern.MatchString(wire.ArtifactRef) || !ValidLifecycleDigest(wire.SHA256) {
		return invalidPlacementParams("invalid named workspace artifact")
	}
	*p = WorkspaceUploadReceipt{
		WorkspaceUploadRequest: wire.WorkspaceUploadRequest,
		WorkspaceUploadResult:  WorkspaceUploadResult{ArtifactURI: wire.ArtifactRef, SHA256: wire.SHA256},
	}
	return nil
}

var opaquePlacementRefPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._/-]{0,511}$`)

// DecodeWorkspaceUploadRequest compares original bytes with the provider's
// accepted admission and frozen source. Zero acceptance cannot authorize staging.
func DecodeWorkspaceUploadRequest(raw json.RawMessage, accepted EnqueueResult, request PlacementEnqueueRequest, requestDigest, sourceRef string) (WorkspaceUploadRequest, error) {
	var p WorkspaceUploadRequest
	if err := decodeNonNullPlacementObject(raw, &p); err != nil {
		return p, err
	}
	expected := WorkspaceUploadRequest{
		PlacementTerminalReceiptParams: PlacementTerminalReceiptParams{RunAdmission: request.Run, AdmissionKey: request.AdmissionKey, DedupNamespaceID: accepted.DedupNamespaceID},
		TaskID:                         request.TaskID, SourceRoot: request.Labels[PlacementLabelProjectRoot], SourceRef: sourceRef, RequestDigest: requestDigest,
	}
	if accepted.Status != "accepted" || accepted.RunContractVersion != RunContractVersion ||
		!samePlacementReceiptIdentity(expected.PlacementTerminalReceiptParams, PlacementTerminalReceiptParams{accepted.RunAdmission, accepted.AdmissionKey, accepted.DedupNamespaceID}) ||
		!sameWorkspaceUploadRequest(p, expected) {
		return p, invalidPlacementParams("workspace upload requires the exact accepted run and source")
	}
	return p, nil
}

func DecodeWorkspaceUploadReceipt(raw json.RawMessage, request WorkspaceUploadRequest) (WorkspaceUploadReceipt, error) {
	var p WorkspaceUploadReceipt
	if err := json.Unmarshal(raw, &p); err != nil {
		return p, err
	}
	if !sameWorkspaceUploadRequest(p.WorkspaceUploadRequest, request) {
		return p, invalidPlacementParams("workspace receipt does not match accepted upload")
	}
	return p, nil
}

func sameWorkspaceUploadRequest(p, expected WorkspaceUploadRequest) bool {
	return samePlacementReceiptIdentity(p.PlacementTerminalReceiptParams, expected.PlacementTerminalReceiptParams) &&
		validPlacementText(p.TaskID, 512) && p.TaskID == expected.TaskID && validPlacementSourceRoot(p.SourceRoot) && p.SourceRoot == expected.SourceRoot &&
		opaquePlacementRefPattern.MatchString(p.SourceRef) && p.SourceRef == expected.SourceRef &&
		ValidLifecycleDigest(p.RequestDigest) && p.RequestDigest == expected.RequestDigest
}
