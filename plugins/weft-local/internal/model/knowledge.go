package model

import (
	"time"

	"wefthq.dev/weft/core/knowledge"
	"wefthq.dev/weft/plugins/weft-local/internal/paramcontract"
)

// Knowledge graph types.
//
// Knowledge graph operations are routed through whichever plugin owns the
// "knowledge" component at runtime (cloud plugin's external-store backend
// in cloud mode; no local backend by design). A local decisions table
// existed in SQLite schema v7-v11 but was dropped in v12 as part of the
// migration to the plugin-owned model.
//
// A prior field-diff audit confirmed this file is structurally identical
// to internal/model/knowledge.go on the host; the only divergence is the
// prose above (host says "cloud-only Mode 3, routed through BFF to
// BigQuery"; plugin says "routed through whichever plugin owns the
// knowledge component at runtime"). Both descriptions are accurate from
// different vantage points — the host model documents the BFF/BigQuery
// path because that is the only live consumer, while the plugin model
// documents the routing abstraction. This is an INTENTIONAL gap (not a
// phantom field): there is no missing struct field, no missing constant,
// and no missing storage column. Do not "fix" by deleting the plugin's
// wider comment — the routing abstraction matters for non-cloud knowledge
// backends (custom plugins, future local Mode 1 revival, etc.).

// Knowledge relation types alias core/knowledge generic relation vocabulary.
const (
	RelationTypeSupersedes    = knowledge.RelationSupersedes
	RelationTypeConflictsWith = knowledge.RelationConflictsWith
	RelationTypeInfluences    = knowledge.RelationInfluences
	RelationTypeParentChild   = knowledge.RelationParentChild
	RelationTypeRelated       = knowledge.RelationRelated
)

// Decision type constants remain plugin-specific SDLC vocabulary.
const (
	DecisionTypeArchitectural = "architectural"
	DecisionTypeFeature       = "feature"
	DecisionTypeTechnical     = "technical"
	DecisionTypeProcess       = "process"
	DecisionTypeStrategic     = "strategic"
)

// DecidedBy attribution constants alias core/knowledge generic source vocabulary.
const (
	DecidedByHuman = knowledge.SourceHuman
	DecidedByAgent = knowledge.SourceAgent
)

// ValidDecidedBy reports whether s is a valid decided_by value.
func ValidDecidedBy(s string) bool {
	return paramcontract.DecisionEnumContains("decided_by", s)
}

// Decision status constants alias core/knowledge generic lifecycle vocabulary.
const (
	DecisionStatusProposed    = knowledge.StatusProposed
	DecisionStatusApproved    = knowledge.StatusApproved
	DecisionStatusImplemented = knowledge.StatusImplemented
	DecisionStatusRejected    = knowledge.StatusRejected
	DecisionStatusSuperseded  = knowledge.StatusSuperseded
)

// ValidDecisionType reports whether s is a valid decision type.
func ValidDecisionType(s string) bool {
	return paramcontract.DecisionEnumContains("type", s)
}

// ValidDecisionStatus reports whether s is a valid decision status.
func ValidDecisionStatus(s string) bool {
	switch s {
	case DecisionStatusProposed,
		DecisionStatusApproved,
		DecisionStatusImplemented,
		DecisionStatusRejected,
		DecisionStatusSuperseded:
		return true
	default:
		return false
	}
}

// ValidRelationType reports whether s is a valid knowledge relation type.
func ValidRelationType(s string) bool {
	switch s {
	case RelationTypeSupersedes,
		RelationTypeConflictsWith,
		RelationTypeInfluences,
		RelationTypeParentChild,
		RelationTypeRelated:
		return true
	default:
		return false
	}
}

// AllDecisionStatuses returns all valid decision status values.
func AllDecisionStatuses() []string {
	return []string{
		DecisionStatusProposed, DecisionStatusApproved,
		DecisionStatusImplemented, DecisionStatusRejected, DecisionStatusSuperseded,
	}
}

// AllRelationTypes returns all valid relation type values.
func AllRelationTypes() []string {
	return []string{
		RelationTypeSupersedes, RelationTypeConflictsWith,
		RelationTypeInfluences, RelationTypeParentChild, RelationTypeRelated,
	}
}

// Decision represents a recorded decision within a project.
type Decision struct {
	ID           string    `json:"id"`
	ProjectID    string    `json:"project_id"`
	Title        string    `json:"title"`
	Description  string    `json:"description"`
	DecisionType string    `json:"decision_type"`
	Status       string    `json:"status"`
	SupersededBy string    `json:"superseded_by,omitempty"`
	Rationale    string    `json:"rationale"`
	Alternatives []string  `json:"alternatives"`
	DecidedBy    string    `json:"decided_by"`   // "human" or "agent" -- attribution for weighting.
	ImpactLevel  string    `json:"impact_level"` // Backend-derived; not set by client.
	Confidence   float64   `json:"confidence"`   // Backend-derived; not set by client.
	CreatedAt    time.Time `json:"created_at"`
	UpdatedAt    time.Time `json:"updated_at"`
}

// CreateDecision holds the fields required to create a new decision.
type CreateDecision struct {
	ProjectID    string   `json:"project_id"`
	Title        string   `json:"title"`
	Description  string   `json:"description"`
	DecisionType string   `json:"decision_type"`
	Rationale    string   `json:"rationale"`
	Alternatives []string `json:"alternatives"`
	DecidedBy    string   `json:"decided_by"`
	Status       string   `json:"status,omitempty"`       // optional; empty = backend default ("proposed")
	ImpactLevel  string   `json:"impact_level,omitempty"` // optional; empty = backend default ("")
	Confidence   float64  `json:"confidence,omitempty"`   // optional; zero = backend default (0.0)
}

// KnowledgeRelationship represents a typed link between two knowledge entities.
type KnowledgeRelationship struct {
	ID           string    `json:"id"`
	SourceID     string    `json:"source_id"`
	SourceType   string    `json:"source_type"`
	TargetID     string    `json:"target_id"`
	TargetType   string    `json:"target_type"`
	RelationType string    `json:"relation_type"`
	Description  string    `json:"description"`
	CreatedAt    time.Time `json:"created_at"`
}

// CreateRelationship holds the fields required to create a new relationship.
type CreateRelationship struct {
	SourceID     string `json:"source_id"`
	SourceType   string `json:"source_type"`
	TargetID     string `json:"target_id"`
	TargetType   string `json:"target_type"`
	RelationType string `json:"relation_type"`
	Description  string `json:"description"`
}

// SearchResult holds the results of a knowledge search query.
type SearchResult struct {
	Items      []SearchItem `json:"items"`
	TotalCount int          `json:"total_count"`
	CorpusSize int          `json:"corpus_size"`
	Query      string       `json:"query"`
	Message    string       `json:"message"`
}

// SearchItem represents a single search hit.
type SearchItem struct {
	ID        string  `json:"id"`
	Type      string  `json:"type"`
	Title     string  `json:"title"`
	Rationale string  `json:"rationale,omitempty"`
	Snippet   string  `json:"snippet"`
	Score     float64 `json:"score"`
	MatchedOn string  `json:"matched_on"`
}

// ContextResult holds contextual knowledge for a topic or entity.
type ContextResult struct {
	Topic         string                  `json:"topic"`
	Items         []ContextItem           `json:"items"`
	Relationships []KnowledgeRelationship `json:"relationships"`
}

// ContextItem represents a single piece of contextual knowledge.
type ContextItem struct {
	ID        string  `json:"id"`
	Type      string  `json:"type"`
	Title     string  `json:"title"`
	Summary   string  `json:"summary"`
	Relevance float64 `json:"relevance"`
	Path      string  `json:"path"`
}

// HistoryEntry records a single change to a decision.
type HistoryEntry struct {
	ID           string    `json:"id"`
	DecisionID   string    `json:"decision_id"`
	FieldChanged string    `json:"field_changed"`
	OldValue     string    `json:"old_value"`
	NewValue     string    `json:"new_value"`
	ChangedBy    string    `json:"changed_by"`
	ChangedAt    time.Time `json:"changed_at"`
}
