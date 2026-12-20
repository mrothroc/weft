package executor

import "wefthq.dev/weft/core/process"

// EngineProvenance names the run-default engine selection that produced a run's
// outcome: the dispatch executor and --model (or that executor's configured
// default when --model is omitted). It is carried by the ad hoc dispatch result
// (text and JSON), the MCP ad hoc result and, on a staged run, the run state
// record. Per-stage effective settings live in StageEngineProvenance.
//
// Provider is the MODEL provider: the vendor that served the model, for
// example "openrouter" for a pi model "openrouter/deepseek/..." on the pi
// adapter, or "openai" for codex. It is derived from what the adapter
// resolved; an adapter with no single provider notion emits "".
type EngineProvenance struct {
	RunID    string `json:"run_id"`
	Executor string `json:"executor"`
	Adapter  string `json:"adapter"`
	Provider string `json:"provider"`
	Model    string `json:"model"`
}

// StageEngineProvenance names the effective engine and model resolved for one
// executed stage visit, and the source that supplied that selection.
type StageEngineProvenance struct {
	Stage  string `json:"stage"`
	Engine string `json:"engine"`
	Model  string `json:"model"`
	Source string `json:"source"`
}

const (
	StageProvenanceSourceStage           = "stage"
	StageProvenanceSourceModelFlag       = "--model"
	StageProvenanceSourceExecutorDefault = "executor-default"
)

// StageProvenanceSource reports where a stage's effective engine/model
// selection came from. A stage declaration is "stage", a checkout-local
// override is its file path, an explicit dispatch model is "--model", and an
// omitted model that inherits the executor configuration is
// "executor-default".
func StageProvenanceSource(base *TaskLease, stage string, settings *process.ExecutionSettings) string {
	if base != nil && base.Workflow != nil {
		if override, ok := base.Workflow.StageOverrides[stage]; ok && (override.Engine != nil || override.Model != nil) {
			return process.LocalExecutionPath
		}
	}
	if settings != nil && (settings.Engine != "" || settings.ModelSet || settings.Model != "") {
		return StageProvenanceSourceStage
	}
	if base != nil && base.Contract.Model != "" {
		return StageProvenanceSourceModelFlag
	}
	return StageProvenanceSourceExecutorDefault
}
