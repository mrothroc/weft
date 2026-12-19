package worker

import (
	"context"
	"fmt"
	"path/filepath"
	"slices"
	"strings"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/process"
)

// resolveProcessDefinition parses the process definition from the workflow spec.
// Inline YAML takes precedence; otherwise it defers to the process loader.
func resolveProcessDefinition(ctx context.Context, projectRoot string, wf *executor.WorkflowSpec) (*process.ProcessDefinition, error) {
	if wf.ProcessYAML != "" {
		return wf.EffectiveDefinition()
	}
	return process.LoadWithOptions(ctx, projectRoot, wf.ProcessName, nil, process.LoadOptions{IgnoreLocalExecution: true})
}

func stateEscalationHandler(def *process.ProcessDefinition, state string) string {
	if def == nil {
		return ""
	}
	s, ok := def.States[state]
	if !ok {
		return ""
	}
	if s.EscalationHandler == "" && (state == "waiting_for_human" || state == "escalated") {
		// Backward compatibility for legacy process YAML that modeled
		// waiting_for_human as an implicit escalation state.
		return state
	}
	return s.EscalationHandler
}

func stateEscalationState(def *process.ProcessDefinition, state string) string {
	if def == nil {
		return ""
	}
	s, ok := def.States[state]
	if !ok {
		return ""
	}
	return s.EscalationState
}

func escalationQuestionTemplate(def *process.ProcessDefinition, state string) string {
	if def == nil {
		return ""
	}
	handler := stateEscalationHandler(def, state)
	if handler == "" {
		return ""
	}
	if template := def.Hints["escalation_handler."+handler]; template != "" {
		return template
	}
	if state == "waiting_for_human" || state == "escalated" {
		if hint := def.Hints["transition."+state]; hint != "" {
			return hint
		}
		if state == "escalated" {
			return def.Hints["transition.waiting_for_human"]
		}
	}
	return ""
}

func stateRetryPrompt(def *process.ProcessDefinition, state string) string {
	if def == nil {
		return ""
	}
	s, ok := def.States[state]
	if !ok {
		return ""
	}
	return s.RetryPrompt
}

func workspaceRootDir(workspace *executor.Workspace) string {
	if workspace == nil {
		return ""
	}
	return workspace.RootDir
}

func buildStateTemplateVars(lease *executor.TaskLease, workspace *executor.Workspace, state, handler string) map[string]string {
	projectName := ""
	if workspace != nil {
		projectName = filepath.Base(workspace.RootDir)
	}
	vars := map[string]string{
		"project_name":       projectName,
		"worktree_path":      workspaceRootDir(workspace),
		"workflow_state":     state,
		"escalation_handler": handler,
	}
	if lease != nil {
		vars["task_id"] = lease.TaskID
	}
	return vars
}

func interpolateStatePrompt(template string, lease *executor.TaskLease, workspace *executor.Workspace) string {
	if template == "" {
		return ""
	}
	return interpolateHint(template, buildStateTemplateVars(lease, workspace, "", ""))
}

func findRetryPrompt(def *process.ProcessDefinition, workState, gateFrom string) string {
	if prompt := stateRetryPrompt(def, gateFrom); prompt != "" {
		return prompt
	}
	return stateRetryPrompt(def, workState)
}

// firstNonEmpty returns the first non-empty string in vals, or "" if all are
// empty. Used to pick a real process state for escalation fallbacks without
// hardcoding any domain-specific state name.
func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}

func findEscalationState(def *process.ProcessDefinition, candidates ...string) (string, string) {
	if def == nil {
		return "", ""
	}

	seen := make(map[string]struct{}, len(candidates))
	for _, state := range candidates {
		if state == "" {
			continue
		}
		if _, ok := seen[state]; ok {
			continue
		}
		seen[state] = struct{}{}
		if handler := stateEscalationHandler(def, state); handler != "" {
			return state, handler
		}
	}

	for _, state := range candidates {
		if state == "" {
			continue
		}
		if escalationState := stateEscalationState(def, state); escalationState != "" {
			if handler := stateEscalationHandler(def, escalationState); handler != "" {
				return escalationState, handler
			}
		}
		for _, next := range def.Transitions[state] {
			if _, ok := seen[next]; ok {
				continue
			}
			seen[next] = struct{}{}
			if handler := stateEscalationHandler(def, next); handler != "" {
				return next, handler
			}
		}
	}

	return "", ""
}

func buildStateEscalationQuestion(def *process.ProcessDefinition, state string, lease *executor.TaskLease, workspace *executor.Workspace) string {
	handler := stateEscalationHandler(def, state)
	question := interpolateHint(escalationQuestionTemplate(def, state), buildStateTemplateVars(lease, workspace, state, handler))
	if question != "" {
		return question
	}
	return fmt.Sprintf("Workflow state %q requires human input before task %s can continue. Worktree path: %s", state, lease.TaskID, workspaceRootDir(workspace))
}

func buildStateEscalationMetadata(state, handler string, workspace *executor.Workspace) map[string]string {
	metadata := map[string]string{
		"workflow_state": state,
		"worktree_path":  workspaceRootDir(workspace),
	}
	if handler != "" {
		metadata["escalation_handler"] = handler
	}
	return metadata
}

// findFirstTerminal returns the first terminal state using the process
// definition's deterministic terminal ordering.
func findFirstTerminal(def *process.ProcessDefinition) string {
	if def == nil {
		return ""
	}
	terminals := def.TerminalStates()
	if len(terminals) > 0 {
		return terminals[0]
	}
	return ""
}

func isWorkPredecessor(def *process.ProcessDefinition, workStates map[string]bool, candidate, from string) bool {
	return workStates[candidate] && slices.Contains(def.Transitions[candidate], from)
}

// findPreviousWorkState returns the first eligible predecessor encountered in
// transition-map iteration, preserving the full runner's rewind selection.
func findPreviousWorkState(def *process.ProcessDefinition, workStates map[string]bool, from string) string {
	for state := range def.Transitions {
		if isWorkPredecessor(def, workStates, state, from) {
			return state
		}
	}
	return ""
}

func interpolateHint(template string, vars map[string]string) string {
	if template == "" {
		return ""
	}
	result := template
	for k, v := range vars {
		result = strings.ReplaceAll(result, "{"+k+"}", v)
	}
	return result
}
