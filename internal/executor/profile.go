package executor

// ExecutorProfile describes an executor's capabilities for orchestrator routing decisions.
type ExecutorProfile struct {
	Provider      string   `json:"provider"`       // "anthropic", "openai", "alibaba"
	CostTier      string   `json:"cost_tier"`      // "high", "medium", "low"
	ContextWindow int      `json:"context_window"` // max tokens
	Strengths     []string `json:"strengths"`      // tags for quick filtering
	Description   string   `json:"description"`    // natural language for LLM orchestrator
}
