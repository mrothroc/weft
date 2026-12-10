package admissionstore

import (
	"context"
	"database/sql"
	"encoding/json"

	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/internal/daemon/placement"
)

const (
	WorkspacePending = "pending"
	WorkspaceStaged  = "staged"
	WorkspaceExpired = "expired"
)

// NamedPlacementState records verified provider replies in the submission JSON.
// Both replies are kept as their verified wire bytes: their wire envelopes are
// owned by daemonproto decoders, while maintenance strictly decodes this state
// by its Go fields.
type NamedPlacementState struct {
	AcceptedResult   json.RawMessage `json:"accepted_result"`
	WorkspaceReceipt json.RawMessage `json:"workspace_receipt,omitempty"`
	Expired          bool            `json:"expired,omitempty"`
}

func (s *NamedPlacementState) WorkspaceState() string {
	switch {
	case s == nil:
		return ""
	case s.Expired:
		return WorkspaceExpired
	case len(s.WorkspaceReceipt) != 0:
		return WorkspaceStaged
	default:
		return WorkspacePending
	}
}

// FinishNamedAcceptance commits the verified reply with the attempt outcome.
func (s *Store) FinishNamedAcceptance(ctx context.Context, r Record, token string, accepted json.RawMessage) (Submission, error) {
	return s.finishSubmission(ctx, r, token, "accepted", nil, accepted)
}

// FinishNamedWorkspace records either a verified receipt or verified expiry.
// The caller holds the occurrence effect lock across the provider operation.
func (s *Store) FinishNamedWorkspace(ctx context.Context, r Record, receipt *daemonproto.WorkspaceUploadReceipt, expired bool) error {
	if !placement.Named(r.Run.Placement) || (receipt != nil) == expired {
		return ErrConflict
	}
	return s.immediate(ctx, func(c *sql.Conn) error {
		if err := currentSubmission(ctx, c, r); err != nil {
			return err
		}
		v, err := loadSubmission(ctx, c, r)
		if err != nil {
			return err
		}
		if v.RecoveryID != "" || v.Generation != r.ObservedRecoveryGeneration {
			return ErrRecovery
		}
		if v.Outcome != "accepted" || v.Named.WorkspaceState() != WorkspacePending {
			return ErrConflict
		}
		if receipt != nil {
			if v.Named.WorkspaceReceipt, err = json.Marshal(receipt); err != nil {
				return err
			}
		}
		v.Named.Expired = expired
		return saveSubmission(ctx, c, r, v)
	})
}
