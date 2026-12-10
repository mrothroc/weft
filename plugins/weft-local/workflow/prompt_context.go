package workflow

import (
	"encoding/json"
	"strings"

	"wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/plugins/weft-local/internal/executorprompt"
)

// AcceptanceCriteriaExtraKey is the context.extra key under which the SDLC
// hydrator (plugins/weft-local/runtimeexecutor) stows a task's acceptance
// criteria in the neutral quest envelope. It lives HERE — in the package that
// owns task-spec field-layout knowledge — so wire readers (this extractor and
// the cloud-worker's spec readers in the cloud plugin) can share the constant
// without dragging the hydrator's storage dependencies into their builds.
const AcceptanceCriteriaExtraKey = "weft-local.acceptance_criteria"

// PromptContextExtractor is the SDLC-aware implementation of
// core/worker.PromptContextExtractor. It owns the knowledge of the task-spec
// field layouts the SDLC plugin emits — the nested "task" envelope (the
// neutral quest shape) AND the flat task_id/task_title/
// task_description/acceptance_criteria fields — which the host worker used to
// hardcode. Moving the shape-sniffing here keeps core/worker free of SDLC
// field-name vocabulary; the host reaches this extractor over the daemon stdio
// protocol (internal/cli prompt-context backend → bridge_daemon_prompt).
//
// Augment reproduces the host's former three-way branch byte-for-byte so the
// rendered prompts are identical to the pre-extraction behaviour.
type PromptContextExtractor struct{}

// NewPromptContextExtractor constructs the stateless SDLC extractor.
func NewPromptContextExtractor() *PromptContextExtractor { return &PromptContextExtractor{} }

var _ worker.PromptContextExtractor = (*PromptContextExtractor)(nil)

// Extract pulls (title, description, acceptance) from whichever SDLC spec shape
// the lease carries. Order of precedence matches the former
// core/worker.extractWorkflowTaskFields exactly: nested task.* first, then
// flat task_* / bare fields as fallbacks.
func (PromptContextExtractor) Extract(taskSpec []byte) worker.PromptFields {
	var spec map[string]any
	if err := json.Unmarshal(taskSpec, &spec); err != nil || spec == nil {
		return worker.PromptFields{}
	}
	title, description, acceptance := extractTaskFields(spec)
	fields := worker.PromptFields{Title: title, Description: description, Acceptance: acceptance}
	fields.AcceptanceBlock = executorprompt.New().RenderAcceptanceBlock(acceptance)
	return fields
}

// Augment injects augmentedDescription back into the spec using the same
// shape-detection the host worker formerly performed in-process:
//   - quest spec            → spec["task"]["description"]
//   - flat task_* fields    → spec["task_description"]
//   - default               → create spec["task"] and set its description
//
// It backfills the task id/title into the chosen shape when absent, matching
// the original logic field-for-field. On any decode/encode failure it returns
// the input spec unchanged so the lease is never corrupted.
func (PromptContextExtractor) Augment(taskSpec []byte, taskID, title, augmentedDescription string) []byte {
	var spec map[string]any
	if err := json.Unmarshal(taskSpec, &spec); err != nil {
		return taskSpec
	}
	if spec == nil {
		spec = make(map[string]any)
	}

	switch {
	case isQuestSpec(spec):
		task := ensureMap(spec, "task")
		if task["id"] == nil || getMapString(task, "id") == "" {
			task["id"] = taskID
		}
		if title != "" && getMapString(task, "title") == "" {
			task["title"] = title
		}
		task["description"] = augmentedDescription
	case usesFlatTaskFields(spec):
		if getMapString(spec, "task_id") == "" {
			spec["task_id"] = taskID
		}
		if title != "" && getMapString(spec, "task_title") == "" {
			spec["task_title"] = title
		}
		spec["task_description"] = augmentedDescription
	default:
		task := ensureMap(spec, "task")
		task["id"] = taskID
		if title != "" {
			task["title"] = title
		}
		task["description"] = augmentedDescription
	}

	updated, err := json.Marshal(spec)
	if err != nil {
		return taskSpec
	}
	return updated
}

func extractTaskFields(spec map[string]any) (title, description, acceptance string) {
	acceptance = extraAcceptance(spec)
	if task, ok := spec["task"].(map[string]any); ok {
		title = getMapString(task, "title")
		description = getMapString(task, "description")
		if acceptance == "" {
			acceptance = firstNonEmpty(
				getMapString(task, "acceptance_criteria"),
				getMapString(task, "acceptanceCriteria"),
			)
		}
	}
	if title == "" {
		title = firstNonEmpty(
			getMapString(spec, "task_title"),
			getMapString(spec, "title"),
		)
	}
	if description == "" {
		description = firstNonEmpty(
			getMapString(spec, "task_description"),
			getMapString(spec, "description"),
		)
	}
	if acceptance == "" {
		acceptance = firstNonEmpty(
			getMapString(spec, "acceptance_criteria"),
			getMapString(spec, "acceptanceCriteria"),
		)
	}
	return title, description, acceptance
}

func extraAcceptance(spec map[string]any) string {
	contextMap, _ := spec["context"].(map[string]any)
	extra, _ := contextMap["extra"].(map[string]any)
	return getMapString(extra, AcceptanceCriteriaExtraKey)
}

// isQuestSpec reports whether spec uses the nested quest envelope.
func isQuestSpec(spec map[string]any) bool {
	if _, ok := spec["task"].(map[string]any); ok {
		return true
	}
	for _, key := range []string{"process", "context", "verification", "agent_guide", "revision"} {
		if _, ok := spec[key]; ok {
			return true
		}
	}
	return false
}

// usesFlatTaskFields reports whether spec uses the flat task_* layout. Mirrors
// the former core/worker helper.
func usesFlatTaskFields(spec map[string]any) bool {
	for _, key := range []string{"task_id", "task_title", "task_description", "acceptance_criteria"} {
		if _, ok := spec[key]; ok {
			return true
		}
	}
	return false
}

func ensureMap(spec map[string]any, key string) map[string]any {
	if existing, ok := spec[key].(map[string]any); ok {
		return existing
	}
	m := make(map[string]any)
	spec[key] = m
	return m
}

func getMapString(m map[string]any, key string) string {
	if m == nil {
		return ""
	}
	value, ok := m[key]
	if !ok {
		return ""
	}
	str, _ := value.(string)
	return str
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if strings.TrimSpace(value) != "" {
			return value
		}
	}
	return ""
}
