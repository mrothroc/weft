package daemon

import (
	"context"
	"encoding/json"
	"fmt"

	"wefthq.dev/weft/internal/executor"
)

// HydratedWorkPayloadSchema is the schema identifier stamped into a scheduler
// lease's WorkItem.Payload. The plugin server (frontier-lease handler) and the
// host neutral hydrator both reference this single constant so the inline-
// hydration payload contract cannot drift between the two processes — the same
// anti-drift discipline that keeps core/plugin/transport shared by host and
// plugin.
const HydratedWorkPayloadSchema = "weft.scheduler.hydrated_work.v2"

// LeaseDecision records the eligibility decision the scheduler made when it
// selected and leased a task. It makes the "orchestration-decided" semantics of
// a scheduler lease explicit and honest: at lease time the plugin applies
// frontier membership, dependency gating, status eligibility, priority
// ordering, and a successful claim. It does NOT run the gated the worker runner
// (preconditions/gates), so PreconditionsChecked and GatesChecked are false —
// that lifecycle remains host-driven (see the design's gated-pipeline
// disposition; exposing it over the wire is a documented follow-up).
type LeaseDecision struct {
	// Mode is the selection mode. Currently always "queue_selection".
	Mode string `json:"mode"`
	// FrontierIDs is the frontier window (scope IDs) the selection ran over.
	FrontierIDs []string `json:"frontier_ids"`
	// Selector names the selection function applied ("scheduler.SelectWork").
	Selector string `json:"selector"`
	// DependencyChecked is true: SelectWork gates on completed blocking deps.
	DependencyChecked bool `json:"dependency_checked"`
	// PreconditionsChecked is false (gated pipeline stays host-driven).
	PreconditionsChecked bool `json:"preconditions_checked"`
	// GatesChecked is false (gated pipeline stays host-driven).
	GatesChecked bool `json:"gates_checked"`
}

// HydratedWorkPayload is the JSON object carried in a scheduler lease's
// WorkItem.Payload. It bundles the fully-hydrated quest (loaded plugin-side at
// lease time) with the selection decision and a few flat summary fields. The
// host's QuestPayloadHydrator decodes Quest back out of it so
// the host needs no plugin-side hydrator in the scheduler path.
//
// This struct is the SHARED, frozen contract: the plugin bridge marshals it and
// the host hydrator unmarshals it from the one definition here.
type HydratedWorkPayload struct {
	Schema   string          `json:"schema"`
	TaskID   string          `json:"task_id"`
	ScopeID  string          `json:"scope_id,omitempty"`
	Priority string          `json:"priority,omitempty"`
	Quest    *executor.Quest `json:"quest"`
	Decision LeaseDecision   `json:"decision"`
}

// QuestPayloadHydrator is the neutral host-side Hydrator for the
// scheduler path. It implements executor.Hydrator by decoding the
// HydratedWorkPayload that BuildHydrationContext placed under
// "work_item_payload" and returning its embedded Quest verbatim.
//
// Because the scheduler hydrates inline at lease time, the host only needs to
// unwrap the quest off the wire. It lives in the neutral daemon package and
// carries no plugin imports.
//
// It exists because internal/executor.MapHydrator maps only flat well-known
// keys (task_id, task_title, ...) and does NOT decode a nested quest
// object — reusing MapHydrator here would silently yield an empty quest.
type QuestPayloadHydrator struct{}

// NewQuestPayloadHydrator constructs the neutral scheduler hydrator.
func NewQuestPayloadHydrator() *QuestPayloadHydrator {
	return &QuestPayloadHydrator{}
}

// Hydrate reads the HydratedWorkPayload from the context map (under
// "work_item_payload", as produced by BuildHydrationContext) and returns the
// embedded Quest. It errors if the payload is absent or carries no
// quest — the scheduler path always hydrates inline, so a missing
// quest is a contract violation, not a recoverable empty-quest fallback.
func (h *QuestPayloadHydrator) Hydrate(_ context.Context, contextMap map[string]any) (*executor.Quest, error) {
	raw, ok := contextMap["work_item_payload"]
	if !ok {
		return nil, fmt.Errorf("scheduler hydrator: context map has no work_item_payload")
	}

	payloadBytes, err := coercePayloadBytes(raw)
	if err != nil {
		return nil, fmt.Errorf("scheduler hydrator: %w", err)
	}

	var payload HydratedWorkPayload
	if err := json.Unmarshal(payloadBytes, &payload); err != nil {
		return nil, fmt.Errorf("scheduler hydrator: decode work payload: %w", err)
	}
	if payload.Quest == nil {
		return nil, fmt.Errorf("scheduler hydrator: work payload has no quest")
	}

	// The lease's TaskSpec is the hydration CONTEXT, and the runtime injects a
	// top-level "revision" into it between gate attempts
	// (core/executor/runtime_revision.go). Lift that back onto the quest so a
	// gated revision retry actually carries the prior gate findings to the
	// engine. payload.Quest was decoded from bytes just above, so setting the
	// field mutates nothing shared.
	if err := executor.DecodeFeedbackContext(contextMap, payload.Quest); err != nil {
		return nil, fmt.Errorf("scheduler hydrator: %w", err)
	}
	return payload.Quest, nil
}

// coercePayloadBytes accepts a work_item_payload context-map value in either of the two shapes
// BuildHydrationContext can produce across process boundaries:
//   - json.RawMessage / []byte (the in-process Go path)
//   - map[string]any (after the payload itself was JSON-decoded on the wire)
func coercePayloadBytes(raw any) ([]byte, error) {
	switch v := raw.(type) {
	case json.RawMessage:
		return v, nil
	case []byte:
		return v, nil
	case string:
		return []byte(v), nil
	case map[string]any:
		return json.Marshal(v)
	default:
		return nil, fmt.Errorf("unexpected payload type %T", raw)
	}
}

var _ executor.Hydrator = (*QuestPayloadHydrator)(nil)
