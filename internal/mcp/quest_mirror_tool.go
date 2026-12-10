package mcp

import (
	"context"
	"encoding/json"
	"log/slog"

	gomcp "github.com/mark3labs/mcp-go/mcp"
)

// QuestEvent is the fire-and-forget activity-mirroring payload emitted after a
// successful mutating quest action. The host forwards it to whichever plugin
// owns the quest component's "fire" sink (an event sink that persists/forwards
// the activity, e.g. to the cloud). The JSON field names are the wire contract
// expected by that sink.
type QuestEvent struct {
	Action     string `json:"action"`
	QuestTitle string `json:"quest_title,omitempty"`
	QuestID    string `json:"quest_id,omitempty"`
	Summary    string `json:"summary,omitempty"`
	StrandID   string `json:"strand_id"`
	// Timestamp is intentionally left unset by the decorator that builds the
	// event. The fire sink stamps it at delivery time so every mirrored event
	// shares a single authoritative clock rather than one per build site.
	Timestamp string `json:"timestamp,omitempty"`
}

// QuestFirer delivers a QuestEvent to the quest "fire" sink. Implementations
// MUST be fire-and-forget: Fire must not block the caller and must never
// surface an error that could alter the user-visible quest tool result.
type QuestFirer interface {
	Fire(event QuestEvent)
}

// mutatingQuestActions is the set of quest actions that change quest state and
// therefore warrant an activity-mirroring event. status and journal are
// read-only and never fire.
var mutatingQuestActions = map[string]bool{
	"new":    true,
	"side":   true,
	"done":   true,
	"switch": true,
	"lobby":  true,
}

// QuestMirrorTool decorates the active quest tool (the weft-local quest proxy)
// and, after a SUCCESSFUL mutating action, fires one activity-mirroring event
// to the quest fire sink via the supplied QuestFirer.
//
// It is intentionally domain-neutral: it parses only the documented quest
// result shape to recover the mirrored fields and treats any parse failure as
// "skip the mirror" — the user-visible quest result is never altered by
// mirroring. The decorator is a no-op (pure pass-through) when the firer is
// nil, so it is safe to apply unconditionally and gate at construction time.
type QuestMirrorTool struct {
	inner    Tool
	firer    QuestFirer
	strandID string
}

// NewQuestMirrorTool wraps inner with quest activity mirroring. A nil firer
// makes the decorator a transparent pass-through.
func NewQuestMirrorTool(inner Tool, firer QuestFirer, strandID string) *QuestMirrorTool {
	return &QuestMirrorTool{inner: inner, firer: firer, strandID: strandID}
}

// Definition delegates to the wrapped tool so the catalog entry is identical to
// the underlying proxy.
func (t *QuestMirrorTool) Definition() gomcp.Tool {
	return t.inner.Definition()
}

// Inner returns the wrapped tool. Used by tests and catalog assertions that
// need to see through the decorator.
func (t *QuestMirrorTool) Inner() Tool {
	return t.inner
}

// Handle forwards to the wrapped tool, then mirrors the action on success.
func (t *QuestMirrorTool) Handle(ctx context.Context, req gomcp.CallToolRequest) (*gomcp.CallToolResult, error) {
	res, err := t.inner.Handle(ctx, req)
	if err != nil {
		// Transport/go-level failure: propagate unchanged, do not mirror.
		return res, err
	}
	if t.firer == nil {
		return res, nil
	}
	// Tool-level failure (nil go-error, IsError result): do not mirror.
	if res == nil || res.IsError {
		return res, nil
	}

	t.maybeFire(req, res)
	return res, nil
}

// maybeFire extracts the mirrored fields from a successful result and fires one
// event for mutating actions only. Any failure to interpret the result is
// logged and swallowed — mirroring must never affect the tool result.
func (t *QuestMirrorTool) maybeFire(req gomcp.CallToolRequest, res *gomcp.CallToolResult) {
	args := req.Params.Arguments
	action, _ := args["action"].(string)
	if !mutatingQuestActions[action] {
		return
	}

	text, ok := resultText(res)
	if !ok {
		slog.Debug("quest mirror: no text content in result, skipping", "action", action)
		return
	}

	event, fire := t.buildEvent(action, args, text)
	if !fire {
		return
	}
	event.StrandID = t.strandID
	t.firer.Fire(event)
}

// buildEvent maps a successful quest result to a QuestEvent. The host
// intentionally parses the quest provider's documented result JSON as a
// best-effort mirror contract: any parse miss silently skips mirroring and
// never changes the user-visible result. Server-side identity derivation and a
// shared neutral projection contract were considered and deferred because this
// mirror is fire-and-forget and non-load-bearing. The bool return is false when
// the action was a no-op (e.g. done with nothing to archive) and must NOT fire.
// summary is sourced from the request arguments (the caller's intent), matching
// the historical mirroring contract.
func (t *QuestMirrorTool) buildEvent(action string, args map[string]any, text string) (QuestEvent, bool) {
	reqSummary, _ := args["summary"].(string)

	switch action {
	case "new", "side":
		var q questResultQuest
		if err := json.Unmarshal([]byte(text), &q); err != nil {
			slog.Debug("quest mirror: parse new/side result failed", "action", action, "error", err)
			return QuestEvent{}, false
		}
		return QuestEvent{Action: action, QuestID: q.ID, QuestTitle: q.Name, Summary: q.Summary}, true

	case "switch":
		var sr struct {
			Matched questResultQuest `json:"matched"`
		}
		if err := json.Unmarshal([]byte(text), &sr); err != nil {
			slog.Debug("quest mirror: parse switch result failed", "error", err)
			return QuestEvent{}, false
		}
		if sr.Matched.ID == "" {
			// No quest was matched — a no-op switch, do not fire an
			// identity-less event (mirrors the done no-op guard above).
			slog.Debug("quest mirror: switch matched no quest, skipping")
			return QuestEvent{}, false
		}
		return QuestEvent{Action: action, QuestID: sr.Matched.ID, QuestTitle: sr.Matched.Name}, true

	case "done":
		var dr struct {
			Archived *questResultQuest `json:"archived"`
		}
		if err := json.Unmarshal([]byte(text), &dr); err != nil {
			slog.Debug("quest mirror: parse done result failed", "error", err)
			return QuestEvent{}, false
		}
		if dr.Archived == nil || dr.Archived.ID == "" {
			// No active quest was completed, or the archived quest carries no
			// identity — a no-op; do not fire an identity-less event (mirrors
			// the switch no-op guard).
			return QuestEvent{}, false
		}
		return QuestEvent{Action: action, QuestID: dr.Archived.ID, QuestTitle: dr.Archived.Name, Summary: reqSummary}, true

	case "lobby":
		// Lobby carries no quest identity in its result; fire the bare action.
		return QuestEvent{Action: action}, true

	default:
		return QuestEvent{}, false
	}
}

// questResultQuest is the minimal projection of a quest object in a quest tool
// result that the mirror needs. Field tags match the quest result wire shape.
type questResultQuest struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Summary string `json:"summary"`
}

// resultText returns the first text-content block of a tool result. It scans
// the content slice rather than assuming Content[0] is text, since the MCP
// spec permits interleaved content kinds.
//
// The quest result contract is a single text block carrying the result JSON, so
// using only the first text block is deliberate: this mirror is best-effort and
// non-load-bearing, and parsing only the first block keeps it simple. Should a
// quest result ever legitimately split its payload across multiple text blocks,
// the parse in buildEvent would miss and silently skip the mirror — an accepted
// limitation given the result never changes for the user.
func resultText(res *gomcp.CallToolResult) (string, bool) {
	if res == nil {
		return "", false
	}
	for _, c := range res.Content {
		if tc, ok := c.(gomcp.TextContent); ok {
			return tc.Text, true
		}
	}
	return "", false
}
