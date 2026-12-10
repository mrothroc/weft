package knowledge

import (
	"context"
	"fmt"
	"strings"
	"time"
)

// Generic relation values. Providers may define additional relation strings.
const (
	RelationSupersedes    = "supersedes"
	RelationConflictsWith = "conflicts_with"
	RelationInfluences    = "influences"
	RelationParentChild   = "parent_child"
	RelationRelated       = "related"
)

// Generic lifecycle values for captured knowledge records.
const (
	StatusProposed    = "proposed"
	StatusApproved    = "approved"
	StatusImplemented = "implemented"
	StatusRejected    = "rejected"
	StatusSuperseded  = "superseded"
)

// Common source labels. Providers may define additional source strings.
const (
	SourceHuman = "human"
	SourceAgent = "agent"
)

// ContextReader is the narrow read port for topic/subject context lookups.
// It is the only knowledge operation the executor context-hydration hook
// depends on, so hook consumers depend on this narrow role interface rather
// than the full set of knowledge graph operations.
type ContextReader interface {
	Context(context.Context, ContextOp) (*ContextResult, error)
}

// Searcher is the narrow read port for knowledge search. It is the
// interface-method counterpart to SearchFunc (the callback form used by
// gate/MCP/daemon composition); callers that hold a provider value and want
// only search depend on this.
type Searcher interface {
	Search(context.Context, SearchOp) (*SearchResult, error)
}

// SearchFunc is the neutral knowledge-search callback used by gate
// composition, MCP guidance, and daemon enqueue paths. Plugins adapt their
// own knowledge stores to this signature so host packages can wire
// knowledge lookups without importing plugin model packages.
//
// The function takes a free-text query, an optional neutral subject scope
// (the plugin's project/tenant/workspace identifier passed opaquely from
// host to plugin), and an upper bound on the number of hits to return.
// It returns the neutral *SearchResult envelope; nil with nil error
// indicates "no hits".
//
// Hoisted to core/knowledge to close the last typing leak in gate composition.
type SearchFunc func(ctx context.Context, query, subject string, limit int) (*SearchResult, error)

// Decision represents a captured knowledge record. Subject, Kind, Source,
// Metadata, and Annotations are provider-defined and intentionally neutral.
type Decision struct {
	ID           string         `json:"id"`
	Subject      string         `json:"subject"`
	Title        string         `json:"title"`
	Description  string         `json:"description"`
	Kind         string         `json:"kind"`
	Status       string         `json:"status"`
	SupersededBy string         `json:"superseded_by,omitempty"`
	Rationale    string         `json:"rationale"`
	Alternatives []string       `json:"alternatives"`
	Source       string         `json:"source"`
	Metadata     map[string]any `json:"metadata,omitempty"`
	Annotations  map[string]any `json:"annotations,omitempty"`
	CreatedAt    time.Time      `json:"created_at"`
	UpdatedAt    time.Time      `json:"updated_at"`
}

// CaptureOp holds the fields required to capture a knowledge record.
type CaptureOp struct {
	Subject      string         `json:"subject"`
	Title        string         `json:"title"`
	Description  string         `json:"description"`
	Kind         string         `json:"kind"`
	Rationale    string         `json:"rationale"`
	Alternatives []string       `json:"alternatives"`
	Source       string         `json:"source"`
	Metadata     map[string]any `json:"metadata,omitempty"`
}

// SearchFilters controls search query parameters.
type SearchFilters struct {
	Subject  string         `json:"subject,omitempty"`
	Kind     string         `json:"kind,omitempty"`
	Status   string         `json:"status,omitempty"`
	Metadata map[string]any `json:"metadata,omitempty"`
	Limit    int            `json:"limit,omitempty"`
	Offset   int            `json:"offset,omitempty"`
}

// SearchOp describes a neutral knowledge search.
type SearchOp struct {
	Query   string        `json:"query"`
	Filters SearchFilters `json:"filters,omitempty"`
}

// SearchResult holds the results of a knowledge search query.
type SearchResult struct {
	Items      []SearchItem `json:"items"`
	TotalCount int          `json:"total_count"`
	CorpusSize int          `json:"corpus_size"`
	Query      string       `json:"query"`
	Message    string       `json:"message"`
}

// SearchResultMessage explains both the relevance order and an empty result.
// Providers share this wording so local and eventually-consistent search arms
// never give callers contradictory guidance.
func SearchResultMessage(totalCount, corpusSize int) string {
	if totalCount == 0 {
		return fmt.Sprintf("No decisions matched among %d searchable decisions. Possible causes are: no prior decision exists; the terms are too specific; or, on eventually-consistent backends, a recent decision has not reached the search projection. Run a known positive-control query before concluding none exists; then try shorter terms or synonyms, or retry after projection delay.", corpusSize)
	}
	return fmt.Sprintf("Found %d matching decisions among %d searchable decisions, ranked by distinct term coverage, title matches, and recency.", totalCount, corpusSize)
}

// DistinctSearchTerms normalizes a query into stable, case-folded terms.
func DistinctSearchTerms(query string) []string {
	seen := make(map[string]struct{})
	terms := make([]string, 0, len(strings.Fields(query)))
	for _, raw := range strings.Fields(query) {
		term := strings.ToLower(raw)
		if _, exists := seen[term]; exists {
			continue
		}
		seen[term] = struct{}{}
		terms = append(terms, term)
	}
	return terms
}

// SearchScore encodes lexicographic term coverage then title coverage in one
// portable numeric score. One additional matched term always outweighs every
// possible title bonus.
func SearchScore(terms []string, title, body string) float64 {
	lowerTitle := strings.ToLower(title)
	lowerBody := strings.ToLower(body)
	matchedTerms := 0
	titleTerms := 0
	for _, term := range terms {
		inTitle := strings.Contains(lowerTitle, term)
		if inTitle {
			titleTerms++
		}
		if inTitle || strings.Contains(lowerBody, term) {
			matchedTerms++
		}
	}
	return float64(matchedTerms*(len(terms)+1) + titleTerms)
}

// SearchItem represents a single search hit.
type SearchItem struct {
	ID        string         `json:"id"`
	Kind      string         `json:"kind"`
	Subject   string         `json:"subject,omitempty"`
	Title     string         `json:"title"`
	Rationale string         `json:"rationale,omitempty"`
	Snippet   string         `json:"snippet"`
	Score     float64        `json:"score"`
	MatchedOn string         `json:"matched_on"`
	Metadata  map[string]any `json:"metadata,omitempty"`
}

// Relationship represents a typed link between two knowledge records or
// provider-defined subjects.
type Relationship struct {
	ID         string         `json:"id"`
	SourceID   string         `json:"source_id"`
	SourceKind string         `json:"source_kind"`
	TargetID   string         `json:"target_id"`
	TargetKind string         `json:"target_kind"`
	Relation   string         `json:"relation"`
	Context    string         `json:"context,omitempty"`
	Metadata   map[string]any `json:"metadata,omitempty"`
	CreatedAt  time.Time      `json:"created_at"`
}

// RelateOp holds the fields required to create a relationship.
type RelateOp struct {
	SourceID   string         `json:"source_id"`
	SourceKind string         `json:"source_kind"`
	TargetID   string         `json:"target_id"`
	TargetKind string         `json:"target_kind"`
	Relation   string         `json:"relation"`
	Context    string         `json:"context,omitempty"`
	Metadata   map[string]any `json:"metadata,omitempty"`
}

// ContextOp describes a context lookup for the neutral host-side context-hook
// provider system (consumed by internal/executor). It is a SEPARATE surface
// from the active plugin's `knowledge action=context` tool: the local
// weft-local stdio handler resolves context by entity_id + entity_type against
// the SQLite store, and the cloud resource API resolves by topic/subject — see
// specs/resource/protocol.md "Context Lookup Contracts". ContextOp's
// Topic/Subject/Kind fields belong to the generic provider contract here and
// are intentionally not the plugin knowledge action's parameters.
type ContextOp struct {
	Topic    string         `json:"topic,omitempty"`
	Subject  string         `json:"subject,omitempty"`
	Kind     string         `json:"kind,omitempty"`
	Metadata map[string]any `json:"metadata,omitempty"`
}

// ContextResult holds contextual knowledge for a topic or subject.
type ContextResult struct {
	Topic         string         `json:"topic"`
	Subject       string         `json:"subject,omitempty"`
	Items         []ContextItem  `json:"items"`
	Relationships []Relationship `json:"relationships"`
}

// ContextItem represents a single piece of contextual knowledge.
type ContextItem struct {
	ID        string         `json:"id"`
	Kind      string         `json:"kind"`
	Title     string         `json:"title"`
	Summary   string         `json:"summary"`
	Relevance float64        `json:"relevance"`
	Path      string         `json:"path"`
	Metadata  map[string]any `json:"metadata,omitempty"`
}

// HistoryOp describes a history lookup.
type HistoryOp struct {
	ID     string `json:"id"`
	Limit  int    `json:"limit,omitempty"`
	Offset int    `json:"offset,omitempty"`
}

// HistoryEntry records a single change to a knowledge record.
type HistoryEntry struct {
	ID           string    `json:"id"`
	DecisionID   string    `json:"decision_id"`
	FieldChanged string    `json:"field_changed"`
	OldValue     string    `json:"old_value"`
	NewValue     string    `json:"new_value"`
	ChangedBy    string    `json:"changed_by"`
	ChangedAt    time.Time `json:"changed_at"`
}

// ValidSource reports whether s is a usable source label.
func ValidSource(s string) bool {
	return strings.TrimSpace(s) != ""
}

// ValidKind reports whether s is a usable provider-defined kind.
func ValidKind(s string) bool {
	return strings.TrimSpace(s) != ""
}

// ValidStatus reports whether s is one of the generic record statuses.
func ValidStatus(s string) bool {
	switch s {
	case StatusProposed, StatusApproved, StatusImplemented, StatusRejected, StatusSuperseded:
		return true
	default:
		return false
	}
}

// ValidRelation reports whether s is one of the built-in generic relations.
func ValidRelation(s string) bool {
	switch s {
	case RelationSupersedes, RelationConflictsWith, RelationInfluences, RelationParentChild, RelationRelated:
		return true
	default:
		return false
	}
}

// Statuses returns all generic record statuses.
func Statuses() []string {
	return []string{StatusProposed, StatusApproved, StatusImplemented, StatusRejected, StatusSuperseded}
}

// Relations returns all built-in generic relation values.
func Relations() []string {
	return []string{RelationSupersedes, RelationConflictsWith, RelationInfluences, RelationParentChild, RelationRelated}
}

// CommonSources returns the built-in source labels.
func CommonSources() []string {
	return []string{SourceHuman, SourceAgent}
}
