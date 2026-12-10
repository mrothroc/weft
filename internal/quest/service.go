package quest

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"wefthq.dev/weft/core/apperrors"
)

// DefaultWorkstream is the workstream used when a caller does not specify one.
const DefaultWorkstream = "main"

// Service provides the neutral cognitive-focus-tracking business logic: a LIFO
// quest stack per workstream with new/side/done/switch/lobby/status/journal
// actions. It is ported from plugins/weft-local/internal/service/quests.go with
// the SDLC work_logs coupling SEVERED — mutations are journaled to
// quest_journal ONLY. It carries no SDLC vocabulary and lives in core.
type Service struct {
	store  *Store
	logger *slog.Logger
}

// NewService constructs a Service over the given quest store.
func NewService(store *Store) *Service {
	return &Service{store: store, logger: slog.Default()}
}

// StatusResult is the interactive-quest status view for a workstream. Field
// json tags mirror the weft-local QuestStatus result so downstream consumers
// (and the activity mirror) read the same shape.
type StatusResult struct {
	ActiveQuest *Quest  `json:"active_quest,omitempty"`
	Stack       []Quest `json:"stack"`
	Stowed      []Quest `json:"stowed"`
	InLobby     bool    `json:"in_lobby"`
}

// NewQuest starts a new quest in the workstream. Returns apperrors.ErrConflict
// when the workstream already has an active-stack quest (complete or archive it
// first) and apperrors.ErrInvalid when name is empty.
func (s *Service) NewQuest(ctx context.Context, workstream, name string) (*Quest, error) {
	if name == "" {
		return nil, fmt.Errorf("quest name is required: %w", apperrors.ErrInvalid)
	}
	workstream = orDefault(workstream)

	stack, err := s.getActiveStack(ctx, workstream)
	if err != nil {
		return nil, fmt.Errorf("new quest: %w", err)
	}
	if len(stack) > 0 {
		return nil, fmt.Errorf("workstream %q already has an active quest; complete or archive it first: %w", workstream, apperrors.ErrConflict)
	}

	pos := 1
	quest, err := s.store.CreateQuest(ctx, CreateQuest{
		Workstream:    workstream,
		Name:          name,
		StackPosition: &pos,
	})
	if err != nil {
		return nil, fmt.Errorf("new quest: %w", err)
	}

	s.logJournal(ctx, quest.ID, JournalEventQuestNew, map[string]any{"name": name})
	return quest, nil
}

// SideQuest pushes a side quest onto the stack, suspending the current active
// quest and inheriting its remaining token budget. Returns
// apperrors.ErrInvalid when name is empty or there is no active quest, and
// apperrors.ErrForbidden when the active quest is archived (read-only).
func (s *Service) SideQuest(ctx context.Context, workstream, name string) (*Quest, error) {
	if name == "" {
		return nil, fmt.Errorf("quest name is required: %w", apperrors.ErrInvalid)
	}
	workstream = orDefault(workstream)

	stack, err := s.getActiveStack(ctx, workstream)
	if err != nil {
		return nil, fmt.Errorf("side quest: %w", err)
	}
	active := findActive(stack)
	if active == nil {
		return nil, fmt.Errorf("no active quest to branch from; use new to start one: %w", apperrors.ErrInvalid)
	}
	if active.Status == QuestStatusArchived {
		return nil, fmt.Errorf("quest %q is archived and read-only: %w", active.ID, apperrors.ErrForbidden)
	}

	suspended := QuestStatusSuspended
	if _, err := s.store.UpdateQuest(ctx, active.ID, UpdateQuest{Status: &suspended}); err != nil {
		return nil, fmt.Errorf("side quest: suspend active: %w", err)
	}

	newPos := maxStackPosition(stack) + 1
	inheritedBudget := 0
	if active.TokenBudget > 0 {
		if remaining := active.TokenBudget - active.TokensUsed; remaining > 0 {
			inheritedBudget = remaining
		}
	}

	quest, err := s.store.CreateQuest(ctx, CreateQuest{
		Workstream:    workstream,
		Name:          name,
		TokenBudget:   inheritedBudget,
		ParentQuestID: active.ID,
		StackPosition: &newPos,
	})
	if err != nil {
		return nil, fmt.Errorf("side quest: %w", err)
	}

	s.logJournal(ctx, quest.ID, JournalEventQuestSide, map[string]any{"name": name, "parent_id": active.ID})
	return quest, nil
}

// Done completes the active quest and resumes its parent (or the next suspended
// quest in the stack, or enters lobby). Returns the completed quest and the
// resumed quest (nil when entering lobby). When there is no active quest it is a
// no-op returning (nil, nil, nil). Returns apperrors.ErrForbidden when the
// active quest is archived.
func (s *Service) Done(ctx context.Context, workstream, summary string) (completed *Quest, resumed *Quest, err error) {
	workstream = orDefault(workstream)

	stack, err := s.getActiveStack(ctx, workstream)
	if err != nil {
		return nil, nil, fmt.Errorf("done: %w", err)
	}
	active := findActive(stack)
	if active == nil {
		return nil, nil, nil
	}
	if active.Status == QuestStatusArchived {
		return nil, nil, fmt.Errorf("quest %q is archived and read-only: %w", active.ID, apperrors.ErrForbidden)
	}

	completedStatus := QuestStatusCompleted
	now := time.Now().UTC()
	nowPtr := &now
	var nilPos *int

	update := UpdateQuest{
		Status:        &completedStatus,
		CompletedAt:   &nowPtr,
		StackPosition: &nilPos,
	}
	if summary != "" {
		update.Summary = &summary
	}
	completed, err = s.store.UpdateQuest(ctx, active.ID, update)
	if err != nil {
		return nil, nil, fmt.Errorf("done: complete active: %w", err)
	}

	s.logJournal(ctx, active.ID, JournalEventQuestDone, map[string]any{"summary": summary})

	// Resume: parent first (only if suspended), then the next suspended in stack.
	if active.ParentQuestID != nil {
		parent, getErr := s.store.GetQuest(ctx, *active.ParentQuestID)
		if getErr == nil && parent.Status == QuestStatusSuspended {
			resumed, err = s.activate(ctx, parent.ID)
			if err != nil {
				return completed, nil, fmt.Errorf("done: resume parent: %w", err)
			}
			return completed, resumed, nil
		}
	}
	for i := range stack {
		q := &stack[i]
		if q.ID == active.ID {
			continue
		}
		if q.Status == QuestStatusSuspended {
			resumed, err = s.activate(ctx, q.ID)
			if err != nil {
				return completed, nil, fmt.Errorf("done: resume next: %w", err)
			}
			return completed, resumed, nil
		}
	}
	return completed, nil, nil
}

// Switch finds a stowed quest by case-insensitive substring match on name,
// stows the current active stack, and reactivates the matched quest. Returns
// the matched quest and any additional matches (alternatives). Returns
// apperrors.ErrInvalid when query is empty and apperrors.ErrNotFound when no
// stowed quest matches.
func (s *Service) Switch(ctx context.Context, workstream, query string) (matched *Quest, alternatives []Quest, err error) {
	if query == "" {
		return nil, nil, fmt.Errorf("query is required: %w", apperrors.ErrInvalid)
	}
	workstream = orDefault(workstream)

	stowed, err := s.store.ListQuestsFiltered(ctx, QuestFilter{Workstream: workstream, Status: QuestStatusStowed})
	if err != nil {
		return nil, nil, fmt.Errorf("switch: list stowed: %w", err)
	}
	queryLower := strings.ToLower(query)
	var matches []Quest
	for _, q := range stowed {
		if strings.Contains(strings.ToLower(q.Name), queryLower) {
			matches = append(matches, *q)
		}
	}
	if len(matches) == 0 {
		return nil, nil, fmt.Errorf("no stowed quests matching %q: %w", query, apperrors.ErrNotFound)
	}
	best := matches[0]
	if len(matches) > 1 {
		alternatives = matches[1:]
	}

	stack, err := s.getActiveStack(ctx, workstream)
	if err != nil {
		return nil, nil, fmt.Errorf("switch: %w", err)
	}
	if err := s.stowStack(ctx, stack); err != nil {
		return nil, nil, fmt.Errorf("switch: stow current: %w", err)
	}

	activeStatus := QuestStatusActive
	pos := 1
	posPtr := &pos
	var nilTime *time.Time
	matched, err = s.store.UpdateQuest(ctx, best.ID, UpdateQuest{
		Status:        &activeStatus,
		StackPosition: &posPtr,
		StowedAt:      &nilTime, // clear stowed_at
	})
	if err != nil {
		return nil, nil, fmt.Errorf("switch: activate: %w", err)
	}

	s.logJournal(ctx, matched.ID, JournalEventQuestSwitch, map[string]any{"query": query})
	return matched, alternatives, nil
}

// Status returns the active-stack + stowed view for a workstream.
func (s *Service) Status(ctx context.Context, workstream string) (*StatusResult, error) {
	workstream = orDefault(workstream)

	stack, err := s.getActiveStack(ctx, workstream)
	if err != nil {
		return nil, fmt.Errorf("status: %w", err)
	}
	stowedPtrs, err := s.store.ListQuestsFiltered(ctx, QuestFilter{Workstream: workstream, Status: QuestStatusStowed})
	if err != nil {
		return nil, fmt.Errorf("status: list stowed: %w", err)
	}
	active := findActive(stack)
	return &StatusResult{
		ActiveQuest: active,
		Stack:       stack,
		Stowed:      derefQuests(stowedPtrs),
		InLobby:     active == nil,
	}, nil
}

// Lobby stows the entire active stack and enters lobby mode. It is a no-op when
// the stack is already empty.
func (s *Service) Lobby(ctx context.Context, workstream string) error {
	workstream = orDefault(workstream)

	stack, err := s.getActiveStack(ctx, workstream)
	if err != nil {
		return fmt.Errorf("lobby: %w", err)
	}
	if len(stack) == 0 {
		return nil
	}
	if err := s.stowStack(ctx, stack); err != nil {
		return fmt.Errorf("lobby: stow stack: %w", err)
	}
	// Lobby is a workstream-level event with no single quest identity; the
	// active quest that was just stowed anchors the journal entry so the
	// append (which requires a quest_id FK) is well-formed.
	s.logJournal(ctx, stack[0].ID, JournalEventQuestLobby, nil)
	return nil
}

// Journal returns quest journal entries for the quest, optionally filtered by
// event type. limit defaults to 10 and is capped at 100.
func (s *Service) Journal(ctx context.Context, questID, eventType string, limit int) ([]QuestJournalEntry, error) {
	if limit <= 0 {
		limit = 10
	}
	if limit > 100 {
		limit = 100
	}
	entries, err := s.store.ListJournalByQuest(ctx, questID)
	if err != nil {
		return nil, fmt.Errorf("journal: %w", err)
	}
	// The store returns oldest-first; the interactive view wants the most
	// recent entries, filtered by event type, bounded by limit.
	out := make([]QuestJournalEntry, 0, len(entries))
	for i := len(entries) - 1; i >= 0; i-- {
		e := entries[i]
		if eventType != "" && e.EventType != eventType {
			continue
		}
		out = append(out, *e)
		if len(out) >= limit {
			break
		}
	}
	return out, nil
}

// --- internal helpers ---

// getActiveStack returns quests with status active or suspended in the
// workstream (active first, then suspended), each ordered by created_at ASC.
func (s *Service) getActiveStack(ctx context.Context, workstream string) ([]Quest, error) {
	active, err := s.store.ListQuestsFiltered(ctx, QuestFilter{Workstream: workstream, Status: QuestStatusActive})
	if err != nil {
		return nil, fmt.Errorf("list active quests: %w", err)
	}
	suspended, err := s.store.ListQuestsFiltered(ctx, QuestFilter{Workstream: workstream, Status: QuestStatusSuspended})
	if err != nil {
		return nil, fmt.Errorf("list suspended quests: %w", err)
	}
	stack := make([]Quest, 0, len(active)+len(suspended))
	stack = append(stack, derefQuests(active)...)
	stack = append(stack, derefQuests(suspended)...)
	return stack, nil
}

// activate transitions a quest to active status and returns the updated row.
func (s *Service) activate(ctx context.Context, id string) (*Quest, error) {
	activeStatus := QuestStatusActive
	return s.store.UpdateQuest(ctx, id, UpdateQuest{Status: &activeStatus})
}

// stowStack transitions all active/suspended quests to stowed, stamping
// stowed_at and clearing stack_position.
func (s *Service) stowStack(ctx context.Context, stack []Quest) error {
	stowed := QuestStatusStowed
	now := time.Now().UTC()
	nowPtr := &now
	var nilPos *int
	for _, q := range stack {
		if q.Status != QuestStatusActive && q.Status != QuestStatusSuspended {
			continue
		}
		if _, err := s.store.UpdateQuest(ctx, q.ID, UpdateQuest{
			Status:        &stowed,
			StowedAt:      &nowPtr,
			StackPosition: &nilPos,
		}); err != nil {
			return fmt.Errorf("stow quest %s: %w", q.ID, err)
		}
	}
	return nil
}

// logJournal appends a quest_journal entry. payload is marshaled to JSON; pass
// nil for an empty payload. A failure is logged and swallowed — journaling must
// never fail a quest mutation. quest_journal is the ONLY sink: no work_logs.
func (s *Service) logJournal(ctx context.Context, questID, eventType string, payload any) {
	if questID == "" {
		return
	}
	payloadJSON := "{}"
	if payload != nil {
		if b, err := json.Marshal(payload); err == nil {
			payloadJSON = string(b)
		}
	}
	if _, err := s.store.AppendJournalEntry(ctx, CreateQuestJournalEntry{
		QuestID:     questID,
		EventType:   eventType,
		PayloadJSON: payloadJSON,
	}); err != nil {
		s.logger.Warn("failed to append quest journal entry",
			"quest_id", questID, "event_type", eventType, "error", err)
	}
}

func findActive(stack []Quest) *Quest {
	for i := range stack {
		if stack[i].Status == QuestStatusActive {
			return &stack[i]
		}
	}
	return nil
}

func maxStackPosition(stack []Quest) int {
	maxPos := 0
	for _, q := range stack {
		if q.StackPosition != nil && *q.StackPosition > maxPos {
			maxPos = *q.StackPosition
		}
	}
	return maxPos
}

func derefQuests(ptrs []*Quest) []Quest {
	out := make([]Quest, 0, len(ptrs))
	for _, p := range ptrs {
		if p != nil {
			out = append(out, *p)
		}
	}
	return out
}

func orDefault(workstream string) string {
	if workstream == "" {
		return DefaultWorkstream
	}
	return workstream
}
