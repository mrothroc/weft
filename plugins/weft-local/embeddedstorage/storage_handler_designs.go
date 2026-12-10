package embeddedstorage

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"wefthq.dev/weft/plugins/weft-local/internal/designapproval"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

// designUpdateRequest is the request envelope for update_design.
type designUpdateRequest struct {
	Entity string           `json:"entity"`
	ID     string           `json:"id"`
	Body   designUpdateBody `json:"body"`
}

type designUpdateBody struct {
	model.UpdateDesign
	ExpectedUpdatedAt *time.Time `json:"expected_updated_at,omitempty"`
}

func (b *designUpdateBody) UnmarshalJSON(data []byte) error {
	var rawFields map[string]json.RawMessage
	if err := json.Unmarshal(data, &rawFields); err != nil {
		return err
	}
	type designUpdateBodyData struct {
		model.UpdateDesign
	}
	var aux designUpdateBodyData
	if err := json.Unmarshal(data, &aux); err != nil {
		return err
	}
	b.UpdateDesign = aux.UpdateDesign

	if expectedRaw, present := rawFields["expected_updated_at"]; present && string(expectedRaw) != "null" {
		var s string
		if err := json.Unmarshal(expectedRaw, &s); err != nil {
			return fmt.Errorf("expected_updated_at: %w", err)
		}
		t, err := time.Parse(time.RFC3339Nano, s)
		if err != nil {
			return fmt.Errorf("expected_updated_at: %w", err)
		}
		b.ExpectedUpdatedAt = &t
	}
	return nil
}

func handleUpdateDesign(store storage.Store) HandlerFunc {
	return func(ctx context.Context, params json.RawMessage) (json.RawMessage, error) {
		var req designUpdateRequest
		if err := json.Unmarshal(params, &req); err != nil {
			return nil, &ProtocolError{Code: "INVALID_PARAMS", Message: fmt.Sprintf("invalid update design params: %v", err)}
		}
		if req.ID == "" {
			return nil, &ProtocolError{Code: "INVALID_PARAMS", Message: "missing required field: id"}
		}

		patch := req.Body.UpdateDesign
		if req.Body.ExpectedUpdatedAt != nil {
			patch.ExpectedUpdatedAt = req.Body.ExpectedUpdatedAt
		}

		if patch.Status != nil && *patch.Status == string(model.DesignStatusApproved) {
			return nil, &ProtocolError{Code: "INVALID_PARAMS", Message: "direct design approval requires the audited operator command. " + designapproval.Guidance("<task-id>", req.ID)}
		}
		if patch.Approver != nil {
			return nil, &ProtocolError{Code: "INVALID_PARAMS", Message: "approver is only accepted by the audited operator command"}
		}
		if patch.Status != nil {
			current, err := store.GetDesign(ctx, req.ID)
			if err != nil {
				return nil, mapStoreError(err, "design")
			}
			if *patch.Status != current.Status {
				if err := runDesignTransition(ctx, store, current, *patch.Status); err != nil {
					return nil, err
				}
			}
		}

		design, err := store.UpdateDesign(ctx, req.ID, patch)
		if err != nil {
			return nil, mapStoreError(err, "design")
		}
		return json.Marshal(design)
	}
}
