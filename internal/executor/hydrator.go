package executor

import (
	"context"
	"fmt"
	"log/slog"

	"wefthq.dev/weft/core/knowledge"
)

// Hydrator assembles a Quest from a context map.
// Implementations populate the quest from arbitrary key-value context
// without requiring any SDLC-specific types.
type Hydrator interface {
	Hydrate(ctx context.Context, contextMap map[string]any) (*Quest, error)
}

// MapHydrator implements Hydrator by mapping well-known keys from a
// generic map[string]any into the corresponding Quest fields.
// Unknown keys are preserved in Context.Extra for downstream consumers.
type MapHydrator struct{}

// NewMapHydrator creates a MapHydrator.
func NewMapHydrator() *MapHydrator {
	return &MapHydrator{}
}

// well-known top-level keys that map to Quest fields.
var wellKnownKeys = map[string]bool{
	"task_id":          true,
	"task_title":       true,
	"task_description": true,
	"task_status":      true,
	"task_priority":    true,
	"agent_guide":      true,
	"knowledge":        true,
	"verification":     true,
	"revision":         true,
	"resume_decisions": true,
}

// well-known per-verification-step keys that map to VerificationStep fields.
// These are read off each map element inside the "verification" slice (not the
// top-level context map), so they live in their own set and intentionally do
// NOT participate in the top-level Extra carve-out below.
var wellKnownVerificationStepKeys = map[string]bool{
	"command":            true,
	"description":        true,
	"timeout":            true,
	"expected_exit_code": true,
}

// Hydrate builds a Quest from a generic context map.
// Well-known keys are mapped to typed fields; all other keys flow
// into Context.Extra.
//
// The manual key mapping is intentional: it provides explicit control over
// which context keys populate which struct fields, makes the mapping
// grep-friendly for debugging, and avoids a reflection/mapstructure
// dependency for a mapping that changes rarely (~20 keys).
func (h *MapHydrator) Hydrate(_ context.Context, contextMap map[string]any) (*Quest, error) {
	quest := &Quest{}
	if err := DecodeFeedbackContext(contextMap, quest); err != nil {
		return nil, err
	}

	// Task fields.
	quest.Task.ID = getString(contextMap, "task_id")
	quest.Task.Title = getString(contextMap, "task_title")
	quest.Task.Description = getString(contextMap, "task_description")
	quest.Task.Status = getString(contextMap, "task_status")
	quest.Task.Priority = getString(contextMap, "task_priority")

	// Agent guide: a domain-owned prompt block that, on the plugin path, the
	// SDLCHydrator sets directly. On the generic map path it arrives as a
	// well-known top-level key.
	quest.AgentGuide = getString(contextMap, "agent_guide")

	// Knowledge context items (slice of maps). Only the neutral keys
	// (id, kind, summary, title, path) are read. SDLC-shaped legacy keys
	// (rationale, decision_type) that appeared in older persisted quest
	// context maps are handled by the plugin's own hydrator
	// (plugins/weft-local/runtimeexecutor.SDLCHydrator) which owns the
	// SDLC storage schema. MapHydrator is generic and must not encode
	// SDLC field name vocabulary.
	for _, d := range toMapSlice(contextMap["knowledge"]) {
		quest.Context.Knowledge = append(quest.Context.Knowledge, knowledge.ContextItem{
			ID:      getString(d, "id"),
			Kind:    getString(d, "kind"),
			Title:   getString(d, "title"),
			Summary: getString(d, "summary"),
			Path:    getString(d, "path"),
		})
	}

	// Verification steps (slice of maps).
	for _, s := range toMapSlice(contextMap["verification"]) {
		quest.Verification = append(quest.Verification, VerificationStep{
			Command:          getString(s, "command"),
			Description:      getString(s, "description"),
			Timeout:          getString(s, "timeout"),
			ExpectedExitCode: getInt(s, "expected_exit_code"),
		})
	}

	// Collect all non-well-known keys into Extra.
	extra := make(map[string]any)
	for k, v := range contextMap {
		if !wellKnownKeys[k] {
			extra[k] = v
		}
	}
	if len(extra) > 0 {
		quest.Context.Extra = extra
	}

	return quest, nil
}

// toMapSlice converts a value to []map[string]any. It handles both the
// native Go type ([]map[string]any) and the type produced by JSON decoding
// ([]any where each element is map[string]any).
func toMapSlice(v any) []map[string]any {
	if v == nil {
		return nil
	}
	// Direct type: e.g., from Go code.
	if ms, ok := v.([]map[string]any); ok {
		return ms
	}
	// JSON-decoded type: []any with map[string]any elements.
	arr, ok := v.([]any)
	if !ok {
		return nil
	}
	result := make([]map[string]any, 0, len(arr))
	for _, elem := range arr {
		if m, ok := elem.(map[string]any); ok {
			result = append(result, m)
		}
	}
	return result
}

// getString safely extracts a string value from a map.
// If the key exists but holds a non-string type and is a well-known key —
// either a top-level Quest key or a per-verification-step key — a warning is
// logged so the mismatch is visible to operators.
func getString(m map[string]any, key string) string {
	v, ok := m[key]
	if !ok {
		return ""
	}
	s, ok := v.(string)
	if !ok {
		if wellKnownKeys[key] || wellKnownVerificationStepKeys[key] {
			slog.Warn("MapHydrator.getString: unexpected type", "key", key, "expected", "string", "got", fmt.Sprintf("%T", v), "value", v)
		}
		return ""
	}
	return s
}

// getInt safely extracts an int value from a map. It accepts the native Go
// type (int) and the type produced by JSON decoding (float64). If the key
// exists but holds an incompatible type and is a well-known per-step key, a
// warning is logged so the mismatch is visible to operators. A missing key
// yields the zero value (0), which is the conventional "success" exit code.
func getInt(m map[string]any, key string) int {
	v, ok := m[key]
	if !ok {
		return 0
	}
	switch n := v.(type) {
	case int:
		return n
	case int64:
		return int(n)
	case float64:
		// JSON decoding renders all numbers as float64.
		return int(n)
	default:
		if wellKnownVerificationStepKeys[key] {
			slog.Warn("MapHydrator.getInt: unexpected type", "key", key, "expected", "int", "got", fmt.Sprintf("%T", v), "value", v)
		}
		return 0
	}
}

// Compile-time check.
var _ Hydrator = (*MapHydrator)(nil)
