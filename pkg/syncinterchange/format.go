// Package syncinterchange defines the domain-neutral, OSS-bound, versioned
// interchange format used to move records between weft stores.
//
// The format may be vendored by storage plugins. Additive entity slices extend the
// envelope without a version bump. SourceID carries the source store ID so later
// import phases can remap child entities from source IDs to fresh target IDs.
//
// The v1 envelope covers projects, releases, epics, journeys, tasks, designs,
// decisions, knowledge relationships, work logs, escalations, task dependency
// edges, and release dependency edges. Task ClaimedBy, ClaimedAt, and LockedBy
// are intentionally excluded because they are non-portable runtime lease and
// lock state; durable Status and CompletedAt are retained. task_progress,
// task_status_log, review_results, quests/strands, and work_sessions are also
// intentionally out of scope for this portable data-interchange format.
package syncinterchange

import (
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

// Version is the current interchange envelope version.
const Version = "weft.interchange/v1"

// ErrUnsupportedVersion marks an envelope whose version is not understood.
var ErrUnsupportedVersion = errors.New("unsupported interchange version")

// EntityType identifies an entity kind in the interchange format.
type EntityType string

const (
	EntityProject    EntityType = "project"
	EntityRelease    EntityType = "release"
	EntityEpic       EntityType = "epic"
	EntityJourney    EntityType = "journey"
	EntityTask       EntityType = "task"
	EntityDesign     EntityType = "design"
	EntityDecision   EntityType = "decision"
	EntityKnowledge  EntityType = "knowledge"
	EntityWorkLog    EntityType = "work_log"
	EntityEscalation EntityType = "escalation"

	EntityTaskDependency    EntityType = "task_dependency"
	EntityReleaseDependency EntityType = "release_dependency"
)

// ValidEntityType reports whether t is a portable entity kind that can appear
// as a polymorphic knowledge relationship endpoint. The two dependency-edge
// kinds (EntityTaskDependency, EntityReleaseDependency) are intentionally
// excluded: they are structural edges that own their own SourceID for ID
// minting but are never themselves the target of a semantic knowledge
// relationship.
func ValidEntityType(t EntityType) bool {
	switch t {
	case EntityProject,
		EntityRelease,
		EntityEpic,
		EntityJourney,
		EntityTask,
		EntityDesign,
		EntityDecision,
		EntityKnowledge,
		EntityWorkLog,
		EntityEscalation:
		return true
	default:
		return false
	}
}

// Project is the project record carried by the interchange format.
type Project struct {
	SourceID    string `json:"source_id"`
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	Status      string `json:"status,omitempty"`
	Priority    string `json:"priority,omitempty"`
	ProcessName string `json:"process_name,omitempty"`
}

// Release is the release record carried by the interchange format.
type Release struct {
	SourceID        string     `json:"source_id"`
	ProjectSourceID string     `json:"project_source_id"`
	Name            string     `json:"name"`
	Description     string     `json:"description,omitempty"`
	Status          string     `json:"status,omitempty"`
	Labels          []string   `json:"labels,omitempty"`
	ReviewedAt      *time.Time `json:"reviewed_at,omitempty"`
	SourceSHA       string     `json:"source_sha,omitempty"`
}

// Epic is the epic record carried by the interchange format.
// purity-allow:sdlc-task-field-wire: acceptance_criteria is a canonical SDLC
// field in the data-portability interchange format. This package is the
// OSS-bound portability schema and carries SDLC field names by design.
type Epic struct {
	SourceID           string     `json:"source_id"`
	ProjectSourceID    string     `json:"project_source_id"`
	Name               string     `json:"name"`
	Description        string     `json:"description,omitempty"`
	Status             string     `json:"status,omitempty"`
	Priority           int        `json:"priority,omitempty"`
	DueDate            *time.Time `json:"due_date,omitempty"`
	AcceptanceCriteria string     `json:"acceptance_criteria,omitempty"` // purity-allow:sdlc-task-field-wire
}

// Journey is the journey record carried by the interchange format.
type Journey struct {
	SourceID     string     `json:"source_id"`
	EpicSourceID string     `json:"epic_source_id,omitempty"`
	Name         string     `json:"name"`
	Description  string     `json:"description,omitempty"`
	Status       string     `json:"status,omitempty"`
	Priority     int        `json:"priority,omitempty"`
	DueDate      *time.Time `json:"due_date,omitempty"`
}

// Task is the task record carried by the interchange format.
// purity-allow:sdlc-task-field-wire: acceptance_criteria is a canonical SDLC
// field in the data-portability interchange format. This package is the
// OSS-bound portability schema and carries SDLC field names by design.
type Task struct {
	SourceID           string     `json:"source_id"`
	ProjectSourceID    string     `json:"project_source_id"`
	EpicSourceID       string     `json:"epic_source_id,omitempty"`
	JourneySourceID    string     `json:"journey_source_id,omitempty"`
	ReleaseSourceID    string     `json:"release_source_id,omitempty"`
	Title              string     `json:"title"`
	Description        string     `json:"description,omitempty"`
	AcceptanceCriteria string     `json:"acceptance_criteria,omitempty"` // purity-allow:sdlc-task-field-wire
	Status             string     `json:"status,omitempty"`
	Priority           string     `json:"priority,omitempty"`
	AssignedTo         string     `json:"assigned_to,omitempty"`
	EstimatedHours     float64    `json:"estimated_hours,omitempty"`
	CompletedAt        *time.Time `json:"completed_at,omitempty"`
	*TaskWSJF
}

// TaskWSJF carries the durable scorecard across stores.
type TaskWSJF struct {
	UserValue       int       `json:"wsjf_user_value"`
	TimeCriticality int       `json:"wsjf_time_criticality"`
	RiskReduction   int       `json:"wsjf_risk_reduction"`
	JobSize         int       `json:"wsjf_job_size"`
	ScoredBy        string    `json:"wsjf_scored_by"`
	ScoredAt        time.Time `json:"wsjf_scored_at"`
}

// Design is the design record carried by the interchange format.
type Design struct {
	SourceID     string `json:"source_id"`
	TaskSourceID string `json:"task_source_id"`
	Content      string `json:"content,omitempty"`
	// Omitempty keeps older envelopes wire-compatible: a missing author
	// decodes to the meaningful "authorship was never recorded" empty value.
	Author     string     `json:"author,omitempty"`
	Status     string     `json:"status,omitempty"`
	ReviewedAt *time.Time `json:"reviewed_at,omitempty"`
}

// Decision is the decision record carried by the interchange format.
type Decision struct {
	SourceID        string `json:"source_id"`
	ProjectSourceID string `json:"project_source_id"`
	Title           string `json:"title"`
	Description     string `json:"description,omitempty"`
	DecisionType    string `json:"decision_type,omitempty"`
	Status          string `json:"status,omitempty"`
	// Omitempty keeps older envelopes wire-compatible: a missing pointer
	// decodes to the meaningful "not superseded" empty value.
	SupersededBy string   `json:"superseded_by,omitempty"`
	Rationale    string   `json:"rationale,omitempty"`
	Alternatives []string `json:"alternatives,omitempty"`
	DecidedBy    string   `json:"decided_by,omitempty"`
	ImpactLevel  string   `json:"impact_level,omitempty"`
	Confidence   float64  `json:"confidence,omitempty"`
}

// WorkLog is the work-log record carried by the interchange format.
type WorkLog struct {
	SourceID     string    `json:"source_id"`
	TaskSourceID string    `json:"task_source_id,omitempty"`
	AgentName    string    `json:"agent_name,omitempty"`
	EventType    string    `json:"event_type,omitempty"`
	Summary      string    `json:"summary,omitempty"`
	CreatedAt    time.Time `json:"created_at"`
}

// Escalation is the escalation record carried by the interchange format.
type Escalation struct {
	SourceID       string            `json:"source_id"`
	TaskSourceID   string            `json:"task_source_id"`
	Question       string            `json:"question,omitempty"`
	Options        []string          `json:"options,omitempty"`
	Metadata       map[string]string `json:"metadata,omitempty"`
	ResolvedAt     *time.Time        `json:"resolved_at,omitempty"`
	Answer         string            `json:"answer,omitempty"`
	ResolvedBy     string            `json:"resolved_by,omitempty"`
	ExecutorName   string            `json:"executor_name,omitempty"`
	ContextSummary string            `json:"context_summary,omitempty"`
	WorktreePath   string            `json:"worktree_path,omitempty"`
	CreatedAt      time.Time         `json:"created_at"`
}

// KnowledgeRelationship is a polymorphic relationship between interchange
// entities.
type KnowledgeRelationship struct {
	SourceID     string     `json:"source_id"`
	FromSourceID string     `json:"from_source_id"`
	FromType     EntityType `json:"from_type"`
	ToSourceID   string     `json:"to_source_id"`
	ToType       EntityType `json:"to_type"`
	RelationType string     `json:"relation_type,omitempty"`
	Description  string     `json:"description,omitempty"`
}

// TaskDependency is a task dependency edge carried by the interchange format.
type TaskDependency struct {
	SourceID              string `json:"source_id"`
	TaskSourceID          string `json:"task_source_id"`
	DependsOnTaskSourceID string `json:"depends_on_task_source_id"`
}

// ReleaseDependency is a release dependency edge carried by the interchange
// format.
type ReleaseDependency struct {
	SourceID                 string `json:"source_id"`
	ReleaseSourceID          string `json:"release_source_id"`
	DependsOnReleaseSourceID string `json:"depends_on_release_source_id"`
}

// Envelope is the top-level interchange payload.
type Envelope struct {
	Version             string                  `json:"version"`
	Projects            []Project               `json:"projects,omitempty"`
	Releases            []Release               `json:"releases,omitempty"`
	Epics               []Epic                  `json:"epics,omitempty"`
	Journeys            []Journey               `json:"journeys,omitempty"`
	Tasks               []Task                  `json:"tasks,omitempty"`
	Designs             []Design                `json:"designs,omitempty"`
	Decisions           []Decision              `json:"decisions,omitempty"`
	Knowledge           []KnowledgeRelationship `json:"knowledge,omitempty"`
	WorkLogs            []WorkLog               `json:"work_logs,omitempty"`
	Escalations         []Escalation            `json:"escalations,omitempty"`
	TaskDependencies    []TaskDependency        `json:"task_dependencies,omitempty"`
	ReleaseDependencies []ReleaseDependency     `json:"release_dependencies,omitempty"`
}

// SourceMap maps source IDs to fresh target IDs returned by import.
type SourceMap map[string]string

// NewEnvelope returns an empty envelope stamped with the current version.
func NewEnvelope() Envelope {
	return Envelope{Version: Version}
}

// Validate verifies the envelope version. Empty Projects is valid.
func (e Envelope) Validate() error {
	if e.Version == "" {
		return errors.New("missing interchange version")
	}
	if e.Version != Version {
		return fmt.Errorf("%w %q", ErrUnsupportedVersion, e.Version)
	}
	return nil
}

// Marshal encodes an envelope as stable, indented JSON.
func Marshal(e Envelope) ([]byte, error) {
	return json.MarshalIndent(e, "", "  ")
}

// Unmarshal decodes an interchange envelope.
func Unmarshal(data []byte) (Envelope, error) {
	var e Envelope
	if err := json.Unmarshal(data, &e); err != nil {
		return Envelope{}, fmt.Errorf("unmarshal interchange envelope: %w", err)
	}
	return e, nil
}
