// Package migrate implements the one-shot data cutover that copies quest data
// (quests, strands, quest_journal) out of the legacy weft-local SDLC store
// (.weft/weft.db) into the core-owned quest store (.weft/quest.db).
//
// The cutover preserves ids and timestamps verbatim, copies only FK-valid rows,
// and dumps FK-orphan rows to a JSON report file instead of inserting them (so
// quest.db's foreign keys are never weakened). It reads the legacy database by
// opening it directly as a SQLite file — it does NOT import plugins/weft-local,
// preserving core purity.
//
// work_sessions is intentionally NOT touched: it is daemon/work provenance that
// stays SDLC-side, not a quest child.
package migrate

import "time"

// TableSummary reports per-table valid/orphan counts.
type TableSummary struct {
	Table  string `json:"table"`
	Source int    `json:"source"`
	Valid  int    `json:"valid"`
	Orphan int    `json:"orphan"`
}

// Orphan is one FK-orphan source row that was NOT copied into quest.db.
type Orphan struct {
	Table   string            `json:"table"`
	ID      string            `json:"id"`
	Reasons []string          `json:"reasons"`
	Row     map[string]any    `json:"row"`
	Refs    map[string]string `json:"refs,omitempty"`
}

// Report is the machine-readable cutover result written to the report file and
// returned to the caller.
type Report struct {
	SourceDB    string         `json:"source_db"`
	BackupDB    string         `json:"backup_db"`
	QuestDB     string         `json:"quest_db"`
	ReportPath  string         `json:"report_path"`
	GeneratedAt time.Time      `json:"generated_at"`
	Summary     []TableSummary `json:"summary"`
	Orphans     []Orphan       `json:"orphans"`
}

// OrphanCount returns the total number of orphan rows across all tables.
func (r *Report) OrphanCount() int { return len(r.Orphans) }

// ValidCount returns the number of valid (copied) rows for a table, or 0 if the
// table is not in the summary.
func (r *Report) ValidCount(table string) int {
	for _, s := range r.Summary {
		if s.Table == table {
			return s.Valid
		}
	}
	return 0
}
