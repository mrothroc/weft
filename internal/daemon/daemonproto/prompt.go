package daemonproto

import "encoding/json"

// Prompt-context protocol method names. Served by the plugin's
// bridge_daemon_prompt.go handlers; driven by the host's
// pluginPromptContextBackend (core/worker.PromptContextExtractor). The plugin
// owns the task-spec field layout; the host forwards opaque bytes.
const (
	MethodPromptExtract = "prompt_extract"
	MethodPromptAugment = "prompt_augment"
)

// PromptExtractParams is the prompt_extract request. TaskSpec is the opaque
// task-spec JSON from the lease.
type PromptExtractParams struct {
	TaskSpec json.RawMessage `json:"task_spec"`
}

// PromptExtractResult is the prompt_extract response: the neutral prompt
// fields the host needs to build a preamble and gate input.
type PromptExtractResult struct {
	Title       string `json:"title"`
	Description string `json:"description"`
	Acceptance  string `json:"acceptance"`
	// AcceptanceBlock is the pre-rendered acceptance prompt block (additive,
	// non-breaking; old peers ignore it, absent decodes to "").
	AcceptanceBlock string `json:"acceptance_block"`
}

// PromptAugmentParams is the prompt_augment request: the host asks the plugin
// to inject AugmentedDescription back into TaskSpec in the correct shape,
// backfilling TaskID/Title where absent.
type PromptAugmentParams struct {
	TaskSpec             json.RawMessage `json:"task_spec"`
	TaskID               string          `json:"task_id"`
	Title                string          `json:"title"`
	AugmentedDescription string          `json:"augmented_description"`
}

// PromptAugmentResult is the prompt_augment response: the updated task-spec
// JSON with the augmented description injected.
type PromptAugmentResult struct {
	TaskSpec json.RawMessage `json:"task_spec"`
}
