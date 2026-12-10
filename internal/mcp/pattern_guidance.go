package mcp

import (
	"encoding/json"
	"fmt"
	"strings"

	gomcp "github.com/mark3labs/mcp-go/mcp"
)

// ActionStep is a single step in the pattern guidance. Command is a tool
// invocation template; Description explains the purpose of the step.
type ActionStep struct {
	Command     string `json:"command"`
	Description string `json:"description"`
}

// RelevantDecision is a compact KB decision summary attached to guidance when
// prior human decisions are relevant to the current action.
type RelevantDecision struct {
	Title     string `json:"title"`
	Rationale string `json:"rationale"`
}

// PatternGuidance provides structured next-step instructions in tool responses.
// Agents use this to know what to do next without guessing.
// TotalSteps always equals len(RequiredActions).
//
// PatternGuidance is a neutral container: it carries whatever next-step text a
// plugin chooses to emit. Core names no domain vocabulary here — the SDLC
// guidance text lives in the weft-local plugin (plugins/weft-local/guidance).
type PatternGuidance struct {
	NextStepRequired       bool               `json:"next_step_required"`
	StepNumber             int                `json:"step_number"`
	TotalSteps             int                `json:"total_steps"`
	RequiredActions        []ActionStep       `json:"required_actions"`
	Guidance               string             `json:"guidance"`
	RelevantDecisions      []RelevantDecision `json:"relevant_decisions,omitempty"`
	SuggestedCommitMessage string             `json:"suggested_commit_message,omitempty"`
}

// Step creates an ActionStep with a command and description.
func Step(cmd, desc string) ActionStep {
	return ActionStep{Command: cmd, Description: desc}
}

// ToolCmd formats a tool invocation string: "<tool> action=<action> <params...>".
// It is the neutral command-string formatter; plugins compose their own
// entity-specific command builders on top of it. Core names no tool or entity
// here.
func ToolCmd(tool, action string, params ...string) string {
	parts := make([]string, 0, 2+len(params))
	parts = append(parts, tool, "action="+action)
	parts = append(parts, params...)
	return strings.Join(parts, " ")
}

// GuidedResult returns entity data with pattern guidance merged at the top level.
// It marshals the entity to a JSON object, then adds "pattern_guidance" alongside
// the entity fields. This is backward-compatible: existing unmarshaling into typed
// structs silently ignores the extra field.
func GuidedResult(data any, guidance PatternGuidance) (*gomcp.CallToolResult, error) {
	entityBytes, err := json.Marshal(data)
	if err != nil {
		return nil, fmt.Errorf("marshalling entity: %w", err)
	}

	// Unmarshal entity into a generic map so we can add guidance alongside.
	var merged map[string]any
	if err := json.Unmarshal(entityBytes, &merged); err != nil || merged == nil {
		// Entity isn't a JSON object (e.g. array) — fall back to nested wrapper.
		wrapped := map[string]any{
			"data":             data,
			"pattern_guidance": guidance,
		}
		b, mErr := json.Marshal(wrapped)
		if mErr != nil {
			return nil, fmt.Errorf("marshalling guided result: %w", mErr)
		}
		return gomcp.NewToolResultText(string(b)), nil
	}

	// Use a key unlikely to collide with entity fields. If somehow it exists,
	// delete the original to avoid confusion — guidance takes precedence.
	delete(merged, "pattern_guidance")
	merged["pattern_guidance"] = guidance
	b, err := json.Marshal(merged)
	if err != nil {
		return nil, fmt.Errorf("marshalling guided result: %w", err)
	}
	return gomcp.NewToolResultText(string(b)), nil
}
