package daemonproto

import (
	"encoding/json"

	coreresult "wefthq.dev/weft/core/result"
)

// Retry-classification protocol method names. Served by the plugin's
// bridge_daemon_retry.go handlers; driven by the host's
// pluginRetryPolicyBackend (core/worker.RetryPolicyProvider).
const (
	MethodRetryClassify = "retry_classify"
	MethodRetryPrompt   = "retry_prompt"
)

// RetryClassifyParams is the retry_classify request.
//
// Annotations is the per-violation opaque policy slice, aligned by index with
// Violations. Each entry is raw JSON (the host marshals whatever the gate
// attached without interpreting it); a null entry means "no policy attached".
type RetryClassifyParams struct {
	GateName    string                 `json:"gate_name"`
	Violations  []coreresult.Violation `json:"violations"`
	Annotations []json.RawMessage      `json:"annotations"`
}

// RetryClassifyResult is the retry_classify response.
//
//   - Labels: parallel to Violations; each is the neutral retry disposition
//     ("AUTO_FIX"|"HUMAN_DECISION"|"ESCALATE"|"").
//   - ShouldEscalate: true when any violation routes to human review.
//   - AutoFixIndices / EscalateIndices: indices into the request's Violations
//     slice for the two Partition groups; the host rebuilds the partitioned
//     subsets from these against its OWN in-memory slices.
type RetryClassifyResult struct {
	Labels          []string `json:"labels"`
	ShouldEscalate  bool     `json:"should_escalate"`
	AutoFixIndices  []int    `json:"auto_fix_indices"`
	EscalateIndices []int    `json:"escalate_indices"`
}

// RetryPromptParams is the retry_prompt request.
type RetryPromptParams struct {
	GateName    string                 `json:"gate_name"`
	Violations  []coreresult.Violation `json:"violations"`
	Annotations []json.RawMessage      `json:"annotations"`
	Fallback    string                 `json:"fallback"`
}

// RetryPromptResult is the retry_prompt response.
type RetryPromptResult struct {
	Question string   `json:"question"`
	Options  []string `json:"options"`
}
