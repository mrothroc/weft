package migrate

import (
	"fmt"

	"wefthq.dev/weft/internal/quest"
)

// classification is the result of splitting source rows into the valid set
// (copied into quest.db) and orphans (dumped to the report). Order slices
// preserve source ordering for deterministic inserts and reports.
type classification struct {
	validQuests      map[string]quest.QuestRow
	validQuestOrder  []string
	validStrands     map[string]quest.StrandRow
	validStrandOrder []string
	validJournal     []quest.JournalRow
	orphans          []Orphan
}

// classify splits source rows into valid vs FK-orphan, computing validity
// against the SOURCE maps (never against insertion progress) with transitive
// propagation:
//
//   - A quest is an orphan if its non-null parent_quest_id references a quest
//     that is missing or itself an orphan (transitive).
//   - A strand is an orphan if its quest_id references a missing/orphan quest,
//     or its non-null parent_strand_id references a missing/orphan strand
//     (transitive).
//   - A quest_journal row is an orphan if its quest_id references a
//     missing/orphan quest, or its non-null strand_id references a
//     missing/orphan strand.
//
// The transitive closure guarantees that after copying only valid rows,
// quest.db's foreign keys are all satisfied (foreign_key_check is empty).
func classify(src *sourceData) *classification {
	cls := &classification{
		validQuests:  map[string]quest.QuestRow{},
		validStrands: map[string]quest.StrandRow{},
	}

	questOrphanReasons := computeQuestOrphans(src)
	strandOrphanReasons := computeStrandOrphans(src, questOrphanReasons)

	// Emit quests in source order.
	for _, id := range src.questOrder {
		q := src.quests[id]
		if reasons, bad := questOrphanReasons[id]; bad {
			cls.orphans = append(cls.orphans, Orphan{
				Table:   "quests",
				ID:      id,
				Reasons: reasons,
				Row:     questRowMap(q),
				Refs:    questRefs(q),
			})
			continue
		}
		cls.validQuests[id] = q
		cls.validQuestOrder = append(cls.validQuestOrder, id)
	}

	// Emit strands in source order.
	for _, id := range src.strandOrder {
		st := src.strands[id]
		if reasons, bad := strandOrphanReasons[id]; bad {
			cls.orphans = append(cls.orphans, Orphan{
				Table:   "strands",
				ID:      id,
				Reasons: reasons,
				Row:     strandRowMap(st),
				Refs:    strandRefs(st),
			})
			continue
		}
		cls.validStrands[id] = st
		cls.validStrandOrder = append(cls.validStrandOrder, id)
	}

	// Journal rows: valid iff quest is valid and (strand NULL or strand valid).
	for _, j := range src.journal {
		var reasons []string
		if _, ok := cls.validQuests[j.QuestID]; !ok {
			reasons = append(reasons, fmt.Sprintf("quest_id %q is missing or orphaned", j.QuestID))
		}
		if j.StrandID.Valid {
			if _, ok := cls.validStrands[j.StrandID.String]; !ok {
				reasons = append(reasons, fmt.Sprintf("strand_id %q is missing or orphaned", j.StrandID.String))
			}
		}
		if len(reasons) > 0 {
			cls.orphans = append(cls.orphans, Orphan{
				Table:   "quest_journal",
				ID:      j.ID,
				Reasons: reasons,
				Row:     journalRowMap(j),
				Refs:    journalRefs(j),
			})
			continue
		}
		cls.validJournal = append(cls.validJournal, j)
	}

	return cls
}

// computeQuestOrphans returns, for every orphan quest id, its concrete
// reason(s). A quest is an orphan if its non-null parent_quest_id chain reaches
// a missing quest. Cycles among present quests are NOT orphans (a valid cycle
// inserts fine under deferred FKs).
func computeQuestOrphans(src *sourceData) map[string][]string {
	// state: 0=unknown, 1=valid, 2=orphan
	const (
		unknown = 0
		valid   = 1
		orphan  = 2
	)
	state := make(map[string]int, len(src.quests))
	reasons := map[string][]string{}

	// resolve determines validity following the parent chain, guarding against
	// cycles with an in-progress marker via the visiting set.
	var resolve func(id string, visiting map[string]bool) int
	resolve = func(id string, visiting map[string]bool) int {
		if s := state[id]; s != unknown {
			return s
		}
		q := src.quests[id]
		if !q.ParentQuestID.Valid {
			state[id] = valid
			return valid
		}
		parentID := q.ParentQuestID.String
		if _, ok := src.quests[parentID]; !ok {
			state[id] = orphan
			reasons[id] = []string{fmt.Sprintf("parent_quest_id %q is missing", parentID)}
			return orphan
		}
		if visiting[id] {
			// Cycle among present quests: treat as valid (deferred FKs accept it).
			state[id] = valid
			return valid
		}
		visiting[id] = true
		ps := resolve(parentID, visiting)
		delete(visiting, id)
		if ps == orphan {
			state[id] = orphan
			reasons[id] = []string{fmt.Sprintf("parent_quest_id %q is orphaned", parentID)}
			return orphan
		}
		state[id] = valid
		return valid
	}

	for _, id := range src.questOrder {
		resolve(id, map[string]bool{})
	}

	out := map[string][]string{}
	for id, s := range state {
		if s == orphan {
			out[id] = reasons[id]
		}
	}
	return out
}

// computeStrandOrphans returns, for every orphan strand id, its reason(s). A
// strand is an orphan if its quest_id is missing/orphan, or its non-null
// parent_strand_id chain reaches a missing/orphan strand.
func computeStrandOrphans(src *sourceData, questOrphans map[string][]string) map[string][]string {
	const (
		unknown = 0
		valid   = 1
		orphan  = 2
	)
	state := make(map[string]int, len(src.strands))
	reasons := map[string][]string{}

	questIsValid := func(qid string) bool {
		if _, ok := src.quests[qid]; !ok {
			return false
		}
		_, bad := questOrphans[qid]
		return !bad
	}

	var resolve func(id string, visiting map[string]bool) int
	resolve = func(id string, visiting map[string]bool) int {
		if s := state[id]; s != unknown {
			return s
		}
		st := src.strands[id]

		// Owning quest must be present and valid.
		if !questIsValid(st.QuestID) {
			state[id] = orphan
			if _, present := src.quests[st.QuestID]; present {
				reasons[id] = []string{fmt.Sprintf("quest_id %q is orphaned", st.QuestID)}
			} else {
				reasons[id] = []string{fmt.Sprintf("quest_id %q is missing", st.QuestID)}
			}
			return orphan
		}

		if !st.ParentStrandID.Valid {
			state[id] = valid
			return valid
		}
		parentID := st.ParentStrandID.String
		if _, ok := src.strands[parentID]; !ok {
			state[id] = orphan
			reasons[id] = []string{fmt.Sprintf("parent_strand_id %q is missing", parentID)}
			return orphan
		}
		if visiting[id] {
			state[id] = valid
			return valid
		}
		visiting[id] = true
		ps := resolve(parentID, visiting)
		delete(visiting, id)
		if ps == orphan {
			state[id] = orphan
			reasons[id] = []string{fmt.Sprintf("parent_strand_id %q is orphaned", parentID)}
			return orphan
		}
		state[id] = valid
		return valid
	}

	for _, id := range src.strandOrder {
		resolve(id, map[string]bool{})
	}

	out := map[string][]string{}
	for id, s := range state {
		if s == orphan {
			out[id] = reasons[id]
		}
	}
	return out
}
