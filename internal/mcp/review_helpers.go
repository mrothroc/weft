package mcp

import "wefthq.dev/weft/internal/provenance"

type reviewFinding struct {
	Severity       string `json:"severity"`
	Category       string `json:"category"`
	Message        string `json:"message"`
	Recommendation string `json:"recommendation"`
	TaskID         string `json:"task_id,omitempty"`
	Source         string `json:"source,omitempty"`
	PolicyAction   string `json:"action_class,omitempty"`
	Fingerprint    string `json:"fingerprint,omitempty"`
	Status         string `json:"status,omitempty"`
	FirstSeen      string `json:"first_seen,omitempty"`
	LastSeen       string `json:"last_seen,omitempty"`
	SourceSession  string `json:"source_session,omitempty"`
}

// ReviewSourceInfo is the normalized source/mode block included in review and
// review_status responses.
type ReviewSourceInfo = provenance.SourceInfo

// NormalizeReviewSource is the MCP-facing wrapper around the shared review
// source metadata helper used by status renderers.
func NormalizeReviewSource(source, gateName string) ReviewSourceInfo {
	return provenance.NormalizeSource(source, gateName)
}
