// Package quest provides core-owned storage for interactive quest (focus)
// tracking. Quests, strands, and the quest journal are stored in a dedicated
// SQLite database (.weft/quest.db) independent of the main project database,
// modeled on internal/daemon/escalation which owns .weft/daemon.db.
//
// Quest is a generic focus-tracking capability (used in non-SDLC projects), so
// it lives in host core rather than the weft-local SDLC plugin. This package
// MUST NOT import plugins/weft-local: it is independent of the SDLC store and
// is validated by `make lint-core-purity`.
package quest

import "time"

// QuestStatus is a quest lifecycle state.
//
// Source of truth: plugins/weft-local/lifecycles/quest-lifecycle.yaml (the
// weft-local model generates these from that YAML). They are duplicated here
// as core-owned constants to keep this package free of a weft-local import
// (core purity). If the lifecycle YAML changes, update QuestStatuses() below;
// the later boundary-guard task adds a schema allowlist + ownership linter.
type QuestStatus string

// Quest lifecycle states, mirroring quest-lifecycle.yaml.
const (
	QuestStatusActive    QuestStatus = "active"
	QuestStatusCompleted QuestStatus = "completed"
	QuestStatusArchived  QuestStatus = "archived"
	QuestStatusStowed    QuestStatus = "stowed"
	QuestStatusSuspended QuestStatus = "suspended"
	QuestStatusCooling   QuestStatus = "cooling"
)

// QuestStatuses returns the quest lifecycle states in deterministic order. The
// returned slice is a fresh copy so callers may not mutate the canonical set.
func QuestStatuses() []string {
	return []string{
		string(QuestStatusActive),
		string(QuestStatusCompleted),
		string(QuestStatusArchived),
		string(QuestStatusStowed),
		string(QuestStatusSuspended),
		string(QuestStatusCooling),
	}
}

// StrandStatus is a strand lifecycle state.
//
// Source of truth: plugins/weft-local/lifecycles/strand-lifecycle.yaml.
// Duplicated here for the same core-purity reason as QuestStatus.
type StrandStatus string

// Strand lifecycle states, mirroring strand-lifecycle.yaml.
const (
	StrandStatusActive    StrandStatus = "active"
	StrandStatusCompleted StrandStatus = "completed"
	StrandStatusArchived  StrandStatus = "archived"
	StrandStatusCooling   StrandStatus = "cooling"
)

// StrandStatuses returns the strand lifecycle states in deterministic order.
// The returned slice is a fresh copy.
func StrandStatuses() []string {
	return []string{
		string(StrandStatusActive),
		string(StrandStatusCompleted),
		string(StrandStatusArchived),
		string(StrandStatusCooling),
	}
}

// Quest journal event types. Mirrors plugins/weft-local/internal/model/quest.go
// so the later data cutover and core service line up.
const (
	JournalEventQuestNew      = "quest_new"
	JournalEventQuestSide     = "quest_side"
	JournalEventQuestDone     = "quest_done"
	JournalEventQuestSwitch   = "quest_switch"
	JournalEventQuestLobby    = "quest_lobby"
	JournalEventDecayCooling  = "decay_cooling"
	JournalEventDecayArchived = "decay_archived"
	JournalEventProbeEmitted  = "probe_emitted"
	JournalEventProbeResponse = "probe_response"
)

// Quest represents a cognitive focus unit within a workstream. Field shapes
// mirror plugins/weft-local/internal/model/quest.go so the later cutover copies
// rows and the core service reads the same shape.
type Quest struct {
	ID            string      `json:"id"`
	Workstream    string      `json:"workstream"`
	Name          string      `json:"name"`
	Description   string      `json:"description"`
	Status        QuestStatus `json:"status"`
	TokenBudget   int         `json:"token_budget"`
	TokensUsed    int         `json:"tokens_used"`
	ParentQuestID *string     `json:"parent_quest_id,omitempty"`
	StackPosition *int        `json:"stack_position,omitempty"`
	Summary       string      `json:"summary"`
	StowedAt      *time.Time  `json:"stowed_at,omitempty"`
	ArchivedAt    *time.Time  `json:"archived_at,omitempty"`
	CreatedAt     time.Time   `json:"created_at"`
	UpdatedAt     time.Time   `json:"updated_at"`
	CompletedAt   *time.Time  `json:"completed_at,omitempty"`
}

// CreateQuest holds the fields required to create a new quest. An empty
// Workstream defaults to "main"; an empty ParentQuestID means no parent.
type CreateQuest struct {
	Workstream    string `json:"workstream"`
	Name          string `json:"name"`
	Description   string `json:"description"`
	TokenBudget   int    `json:"token_budget,omitempty"`
	ParentQuestID string `json:"parent_quest_id,omitempty"`
	StackPosition *int   `json:"stack_position,omitempty"`
}

// Strand represents a line of work within a quest. Field shapes mirror
// plugins/weft-local/internal/model/strand.go.
type Strand struct {
	ID             string       `json:"id"`
	QuestID        string       `json:"quest_id"`
	Name           string       `json:"name"`
	Description    string       `json:"description"`
	Status         StrandStatus `json:"status"`
	TokenBudget    int          `json:"token_budget"`
	TokensUsed     int          `json:"tokens_used"`
	ParentStrandID *string      `json:"parent_strand_id,omitempty"`
	CreatedAt      time.Time    `json:"created_at"`
	UpdatedAt      time.Time    `json:"updated_at"`
	CompletedAt    *time.Time   `json:"completed_at,omitempty"`
	ArchivedAt     *time.Time   `json:"archived_at,omitempty"`
}

// CreateStrand holds the fields required to create a new strand. An empty
// ParentStrandID means no parent.
type CreateStrand struct {
	QuestID        string `json:"quest_id"`
	Name           string `json:"name"`
	Description    string `json:"description"`
	TokenBudget    int    `json:"token_budget,omitempty"`
	ParentStrandID string `json:"parent_strand_id,omitempty"`
}

// UpdateQuest holds a partial update to a quest. A nil field is left unchanged.
//
// Nullable columns that must support CLEARING to SQL NULL use a
// pointer-to-pointer (**T): nil means "leave unchanged", a non-nil pointer to a
// nil value means "set to NULL", and a non-nil pointer to a non-nil value means
// "set to that value". This distinguishes "don't touch" from "clear" — required
// by done/lobby/switch which clear stack_position and stowed_at. The shape
// mirrors plugins/weft-local/internal/model/quest.go's UpdateQuest so the port
// preserves the exact status-machine semantics.
type UpdateQuest struct {
	Name          *string      `json:"name,omitempty"`
	Description   *string      `json:"description,omitempty"`
	Status        *QuestStatus `json:"status,omitempty"`
	TokenBudget   *int         `json:"token_budget,omitempty"`
	TokensUsed    *int         `json:"tokens_used,omitempty"`
	ParentQuestID **string     `json:"parent_quest_id,omitempty"`
	StackPosition **int        `json:"stack_position,omitempty"`
	Summary       *string      `json:"summary,omitempty"`
	StowedAt      **time.Time  `json:"stowed_at,omitempty"`
	ArchivedAt    **time.Time  `json:"archived_at,omitempty"`
	CompletedAt   **time.Time  `json:"completed_at,omitempty"`
}

// QuestFilter specifies criteria for listing quests. Zero-value fields are not
// applied. Mirrors plugins/weft-local/internal/storage.QuestFilter.
type QuestFilter struct {
	Workstream    string      `json:"workstream,omitempty"`
	Status        QuestStatus `json:"status,omitempty"`
	UpdatedBefore *time.Time  `json:"updated_before,omitempty"`
	Limit         int         `json:"limit,omitempty"`
	Offset        int         `json:"offset,omitempty"`
}

// QuestJournalEntry represents a single immutable event in a quest's journal.
// Field shapes mirror plugins/weft-local/internal/model/quest.go.
type QuestJournalEntry struct {
	ID          string    `json:"id"`
	QuestID     string    `json:"quest_id"`
	StrandID    string    `json:"strand_id,omitempty"`
	EventType   string    `json:"event_type"`
	PayloadJSON string    `json:"payload_json"`
	CreatedAt   time.Time `json:"created_at"`
}

// CreateQuestJournalEntry holds the fields required to append a journal entry.
// An empty StrandID stores SQL NULL. An empty PayloadJSON defaults to "{}".
type CreateQuestJournalEntry struct {
	QuestID     string `json:"quest_id"`
	StrandID    string `json:"strand_id,omitempty"`
	EventType   string `json:"event_type"`
	PayloadJSON string `json:"payload_json"`
}
