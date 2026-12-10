package quest

import (
	"context"
	"encoding/json"
	"fmt"

	"wefthq.dev/weft/core/apperrors"
)

// Handler decodes interactive-quest tool arguments and dispatches to the
// Service, returning result JSON in the shape the host activity mirror and the
// CLI/MCP surface expect. It is transport-agnostic: the host wires it onto an
// in-process transport (see internal/app). Errors are returned wrapped with the
// neutral core/apperrors sentinels; the transport wiring maps them to protocol
// error codes.
type Handler struct {
	svc *Service
}

// NewHandler constructs a Handler over the given service.
func NewHandler(svc *Service) *Handler {
	return &Handler{svc: svc}
}

// questArgs is the union of arguments accepted across the 7 quest actions. It
// mirrors the weft-local quest handler's parameter set (handlers_quest.go).
type questArgs struct {
	Action     string `json:"action"`
	Workstream string `json:"workstream,omitempty"`
	Title      string `json:"title,omitempty"`
	Summary    string `json:"summary,omitempty"`
	Query      string `json:"query,omitempty"`
	QuestID    string `json:"quest_id,omitempty"`
	EventType  string `json:"event_type,omitempty"`
	Limit      int    `json:"limit,omitempty"`
}

// Handle dispatches a single quest tool invocation. args is the raw JSON
// arguments object ({action, workstream, title, ...}). It returns the result
// JSON for the action, or an error wrapped with an apperrors sentinel
// (ErrInvalid for a missing/unknown action or a missing required field).
func (h *Handler) Handle(ctx context.Context, args json.RawMessage) (json.RawMessage, error) {
	var a questArgs
	if err := json.Unmarshal(args, &a); err != nil {
		return nil, fmt.Errorf("parse quest arguments: %v: %w", err, apperrors.ErrInvalid)
	}
	switch a.Action {
	case "status":
		return marshalResult(h.svc.Status(ctx, a.Workstream))
	case "new":
		if a.Title == "" {
			return nil, fmt.Errorf("missing required field: title: %w", apperrors.ErrInvalid)
		}
		return marshalResult(h.svc.NewQuest(ctx, a.Workstream, a.Title))
	case "side":
		if a.Title == "" {
			return nil, fmt.Errorf("missing required field: title: %w", apperrors.ErrInvalid)
		}
		return marshalResult(h.svc.SideQuest(ctx, a.Workstream, a.Title))
	case "done":
		completed, resumed, err := h.svc.Done(ctx, a.Workstream, a.Summary)
		if err != nil {
			return nil, err
		}
		return json.Marshal(map[string]any{"archived": completed, "resumed": resumed})
	case "switch":
		if a.Query == "" {
			return nil, fmt.Errorf("missing required field: query: %w", apperrors.ErrInvalid)
		}
		matched, alternatives, err := h.svc.Switch(ctx, a.Workstream, a.Query)
		if err != nil {
			return nil, err
		}
		return json.Marshal(map[string]any{"matched": matched, "alternatives": alternatives})
	case "journal":
		entries, err := h.svc.Journal(ctx, a.QuestID, a.EventType, a.Limit)
		if err != nil {
			return nil, err
		}
		return json.Marshal(map[string]any{"data": entries})
	case "lobby":
		if err := h.svc.Lobby(ctx, a.Workstream); err != nil {
			return nil, err
		}
		return json.Marshal(map[string]any{"status": "in_lobby"})
	case "":
		return nil, fmt.Errorf("missing required field: action: %w", apperrors.ErrInvalid)
	default:
		return nil, fmt.Errorf("unknown quest action %q: %w", a.Action, apperrors.ErrInvalid)
	}
}

// marshalResult JSON-encodes a (value, error) pair, short-circuiting on error.
// Used for the single-value actions.
func marshalResult[T any](v T, err error) (json.RawMessage, error) {
	if err != nil {
		return nil, err
	}
	return json.Marshal(v)
}
