package daemonproto

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"math"
	"path/filepath"
	"slices"
	"strings"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/jsonstrict"
)

func DecodeClosed(raw json.RawMessage, out any) error {
	if err := jsonstrict.Decode(raw, out, jsonstrict.WithMaxDepth(jsonstrict.CompatibleMaxDepth), jsonstrict.WithMaxBytes(jsonstrict.OpenMaxBytes)); err != nil {
		pe := ErrorWithKind(CodeInvalidParams, err.Error(), "strict_json_upgrade_required")
		pe.Details["rule"] = err.(*jsonstrict.Error).Rule
		return pe
	}

	return nil
}

// DecodeTaskAdhocParams refuses unsigned wire requests, including old envelopes
// relabelled v2. Archival decoding below never grants effect permission.
func DecodeTaskAdhocParams(raw json.RawMessage) (TaskAdhocParams, error) {
	return TaskAdhocParams{}, AdhocReferenceFailure("adhoc_reference_required")
}

func DecodeArchivedTaskAdhocParams(raw json.RawMessage) (TaskAdhocParams, error) {
	var p TaskAdhocParams
	if err := DecodeClosed(raw, &p); err != nil {
		return p, err
	}
	if p.Operation.Kind == "artifact" && len(raw) > executor.MaxArtifactWireBytes {
		return p, executor.ArtifactFailure("ARTIFACT_TOO_LARGE", nil)
	}
	i, a := p.Intent, p.Intent.Authority
	for _, s := range []string{i.BindingID, i.ReservationID, i.ActorID, i.StoreID, a.AuthorityID, a.OwnerID, a.TaskRef} {
		if strings.TrimSpace(s) == "" || strings.ContainsRune(s, 0) {
			return p, Error(CodeInvalidParams, "complete task coordination reference required")
		}
	}
	if i.Version != 1 || a.Run.Validate() != nil || a.Run.Placement != "adhoc" || a.Run.Attempt > math.MaxInt64 || !filepath.IsAbs(a.SourceRoot) || filepath.Clean(a.SourceRoot) != a.SourceRoot || a.TTLNS <= 0 || a.CadenceNS <= 0 || a.CadenceNS >= a.TTLNS || !json.Valid(i.Command) {
		return p, Error(CodeInvalidParams, "invalid task coordination reference")
	}
	if strings.TrimSpace(p.Operation.ID) == "" || strings.ContainsRune(p.Operation.ID, 0) || p.Operation.Kind == "" {
		return p, Error(CodeInvalidParams, "operation required")
	}
	sum := sha256.Sum256(p.Operation.Payload)
	if p.Operation.Digest != hex.EncodeToString(sum[:]) {
		return p, Error(CodeInvalidParams, "operation digest mismatch")
	}
	var payload struct {
		Version int             `json:"version"`
		Kind    string          `json:"kind"`
		Value   TaskAdhocIntent `json:"value"`
	}
	if err := DecodeClosed(p.Operation.Payload, &payload); err != nil {
		return p, err
	}
	// Normalize command JSON; compare bindings semantically and scope fields exactly.
	left, right := payload.Value, i
	commandsEqual, err := sameJSONValues(left.Command, right.Command)
	if err != nil {
		return p, Error(CodeInvalidParams, err.Error())
	}
	left.Command = nil
	right.Command = nil
	if payload.Version != 1 || payload.Kind != p.Operation.Kind || !sameTaskAdhocIntent(left, right) || !commandsEqual {
		return p, Error(CodeInvalidParams, "intent differs from authenticated operation")
	}
	return p, nil
}
func DecodeTaskAdhocReserveParams(raw json.RawMessage) (TaskAdhocParams, error) {
	return decodeTaskAdhocKind(raw, "reserve")
}
func DecodeTaskAdhocReleaseParams(raw json.RawMessage) (TaskAdhocParams, error) {
	return decodeTaskAdhocKind(raw, "release")
}
func DecodeTaskAdhocInspectParams(raw json.RawMessage) (TaskAdhocParams, error) {
	return DecodeTaskAdhocParams(raw)
}
func DecodeTaskAdhocApplyParams(raw json.RawMessage) (TaskAdhocParams, error) {
	p, err := DecodeTaskAdhocParams(raw)
	if err != nil {
		return p, err
	}
	switch p.Operation.Kind {
	case "artifact", "activate", "progress", "state", "gate", "complete", "fail", "escalate", "close":
		return p, nil
	}
	return p, Error(CodeInvalidParams, "unsupported task apply operation")
}
func decodeTaskAdhocKind(raw json.RawMessage, kind string) (TaskAdhocParams, error) {
	p, err := DecodeTaskAdhocParams(raw)
	if err == nil && p.Operation.Kind != kind {
		err = Error(CodeInvalidParams, "incorrect task operation")
	}
	return p, err
}
func DecodeTaskAdhocReceipt(raw json.RawMessage, p TaskAdhocParams) (TaskAdhocReceipt, error) {
	return TaskAdhocReceipt{}, AdhocReferenceFailure("adhoc_reference_required")
}

func DecodeArchivedTaskAdhocReceipt(raw json.RawMessage, p TaskAdhocParams) (TaskAdhocReceipt, error) {
	var r TaskAdhocReceipt
	if p.Operation.Kind == "artifact" && len(raw) > executor.MaxArtifactWireBytes {
		return r, executor.ArtifactFailure("ARTIFACT_TOO_LARGE", nil)
	}
	if err := DecodeClosed(raw, &r); err != nil {
		return r, err
	}
	i := p.Intent
	if r.Version != 1 || r.OperationID != p.Operation.ID || r.Kind != p.Operation.Kind || r.Digest != p.Operation.Digest || r.BindingID != i.BindingID || r.ReservationID != i.ReservationID || r.TaskRef != i.Authority.TaskRef || r.ActorID != i.ActorID || r.StoreID != i.StoreID || !r.Run.Equal(i.Authority.Run) {
		return r, Error(CodeInvalidParams, "task receipt reference mismatch")
	}
	if p.Operation.Kind != "artifact" && r.ArtifactReason != "" {
		return r, Error(CodeInvalidParams, "unexpected artifact failure reason")
	}
	if p.Operation.Kind == "artifact" && r.Phase == "refused" && !slices.Contains(executor.ArtifactFailureReasons(), r.ArtifactReason) {
		return r, Error(CodeInvalidParams, "typed artifact refusal reason required")
	}
	if p.Operation.Kind == "artifact" && r.Phase != "refused" {
		command, err := DecodeTaskAdhocCommand(p.Intent.Command)
		if err != nil {
			return r, err
		}
		if command.Artifact == nil || r.Artifact == nil {
			return r, Error(CodeInvalidParams, "artifact acknowledgment required")
		}
		if (command.ArtifactFeedbackVersion == 0 && r.Artifact.Findings != nil) ||
			(command.ArtifactFeedbackVersion == 1 && r.Artifact.Review == "revision_required" && len(r.Artifact.Findings) == 0) {
			return r, executor.ArtifactFailure("ARTIFACT_ACK_MISMATCH", nil)
		}
		if err := executor.ValidateArtifactAck(*command.Artifact, *r.Artifact); err != nil {
			return r, err
		}
	} else if r.Artifact != nil {
		return r, Error(CodeInvalidParams, "unexpected artifact acknowledgment")
	}
	switch r.Phase {
	case "reserved", "active", "closing", "closed", "refused":
		return r, validateTaskAdhocReceiptEvent(r, p)
	}
	return r, Error(CodeInvalidParams, "invalid task receipt phase")
}

func sameTaskAdhocIntent(left, right TaskAdhocIntent) bool {
	a, b := left.Authority, right.Authority
	return bytes.Equal(left.Command, right.Command) &&
		left.Version == right.Version && left.BindingID == right.BindingID &&
		left.ReservationID == right.ReservationID && left.ActorID == right.ActorID &&
		left.StoreID == right.StoreID && a.AuthorityID == b.AuthorityID &&
		a.Run.Equal(b.Run) && a.OwnerID == b.OwnerID && a.SourceRoot == b.SourceRoot &&
		a.TaskRef == b.TaskRef && a.TTLNS == b.TTLNS && a.CadenceNS == b.CadenceNS
}
