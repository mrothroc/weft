package daemonproto

// Costs protocol method name. Served by the local plugin's bridge_daemon_cost.go
// handler; driven from the host by the MCP `daemon` tool's `action=costs`
// (internal/mcp ProtocolCostsQuerier). The former `weft daemon costs` CLI was
// retired with the daemon command noun.
const MethodCostsSummary = "costs_summary"

// CostsSummaryParams is the costs_summary request. SinceUnixNanos carries the
// lower bound as Unix nanoseconds to keep the daemon transport scalar-only.
// GroupID, when non-empty, filters a group_by=release|project summary down to a
// single opaque group ID (the release or project ID); it is ignored for
// group_by=executor. Empty means "all groups", preserving the prior behavior.
type CostsSummaryParams struct {
	GroupBy        string `json:"group_by"`
	GroupID        string `json:"group_id"`
	SinceUnixNanos int64  `json:"since_unix_nanos"`
}

// CostExecutorSummary holds aggregated cost data for a single executor.
type CostExecutorSummary struct {
	ExecutorName  string  `json:"executor_name"`
	InputTokens   int64   `json:"input_tokens"`
	OutputTokens  int64   `json:"output_tokens"`
	TotalAmount   float64 `json:"total_cost_usd"`
	SessionCount  int     `json:"session_count"`
	AverageAmount float64 `json:"avg_cost_usd"`
}

// CostGroupSummary holds aggregated cost data for an opaque plugin-owned group.
type CostGroupSummary struct {
	GroupKind     string  `json:"group_kind"`
	GroupID       string  `json:"group_id"`
	GroupLabel    string  `json:"group_label"`
	InputTokens   int64   `json:"input_tokens"`
	OutputTokens  int64   `json:"output_tokens"`
	TotalAmount   float64 `json:"total_cost_usd"`
	SessionCount  int     `json:"session_count"`
	AverageAmount float64 `json:"avg_cost_usd"`
}

// CostTotalSummary holds grand-total aggregated cost data.
type CostTotalSummary struct {
	InputTokens   int64   `json:"input_tokens"`
	OutputTokens  int64   `json:"output_tokens"`
	TotalAmount   float64 `json:"total_cost_usd"`
	SessionCount  int     `json:"session_count"`
	AverageAmount float64 `json:"avg_cost_usd"`
}

// CostsSummaryResult is the costs_summary response.
type CostsSummaryResult struct {
	GroupBy   string                `json:"group_by"`
	Executors []CostExecutorSummary `json:"executors,omitempty"`
	Groups    []CostGroupSummary    `json:"groups,omitempty"`
	Total     *CostTotalSummary     `json:"total,omitempty"`
}
