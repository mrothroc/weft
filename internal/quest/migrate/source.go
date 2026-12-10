package migrate

import (
	"context"
	"database/sql"
	"fmt"
	"net/url"

	"wefthq.dev/weft/internal/quest"
)

// sourceData holds the quest rows read verbatim from the source snapshot, keyed
// by id, plus their original ordering so the report and inserts are
// deterministic.
type sourceData struct {
	quests      map[string]quest.QuestRow
	questOrder  []string
	strands     map[string]quest.StrandRow
	strandOrder []string
	journal     []quest.JournalRow
}

// readSource opens the backup snapshot read-only and reads the three quest
// tables verbatim. immutable=1 is safe here: the snapshot has no concurrent
// writer and VACUUM INTO already folded any WAL content.
func readSource(ctx context.Context, snapshotPath string) (*sourceData, error) {
	dsn := "file:" + (&url.URL{Path: snapshotPath}).EscapedPath() + "?mode=ro&immutable=1"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("cutover: opening source snapshot: %w", err)
	}
	db.SetMaxOpenConns(1)
	defer func() { _ = db.Close() }()

	if _, err := db.ExecContext(ctx, `PRAGMA query_only=ON`); err != nil {
		return nil, fmt.Errorf("cutover: setting query_only on snapshot: %w", err)
	}

	rows, err := quest.ReadMigrationRows(ctx, db)
	if err != nil {
		return nil, err
	}
	sd := &sourceData{
		quests:  make(map[string]quest.QuestRow, len(rows.Quests)),
		strands: make(map[string]quest.StrandRow, len(rows.Strands)),
		journal: rows.Journal,
	}
	for _, row := range rows.Quests {
		sd.quests[row.ID] = row
		sd.questOrder = append(sd.questOrder, row.ID)
	}
	for _, row := range rows.Strands {
		sd.strands[row.ID] = row
		sd.strandOrder = append(sd.strandOrder, row.ID)
	}
	return sd, nil
}
