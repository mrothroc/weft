package executor

// EngineProvenance names the engine selection that produced a run's outcome.
// It is carried by the ad hoc dispatch result (text and JSON), the MCP ad hoc
// result and, on a staged run, the run state record.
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
