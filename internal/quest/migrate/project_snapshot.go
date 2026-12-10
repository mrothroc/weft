package migrate

import (
	"context"
	"crypto/rand"
	"errors"
	"path/filepath"

	"wefthq.dev/weft/internal/quest"
	"wefthq.dev/weft/internal/storepaths"
)

// ErrQuestReplayConflict identifies a populated quest destination with distinct work.
var ErrQuestReplayConflict = quest.ErrDifferentMigrationRows

// CutoverFromSnapshot imports the quest rows from the store owner's durable backup.
func CutoverFromSnapshot(ctx context.Context, sourceDB, snapshotDB, questDB string) (status, reportPath string, err error) {
	protected := []string{sourceDB, sourceDB + "-wal", sourceDB + "-shm", sourceDB + "-journal", snapshotDB}
	target, err := storepaths.RefuseProtectedDestination(questDB, protected, quest.QuestDestinationKind)
	if err != nil {
		return "", "", err
	}
	defer func() { err = errors.Join(err, target.Close()) }()
	reportPath = filepath.Join(filepath.Dir(questDB), "quest-cutover-"+rand.Text()+".json")
	report, cls, err := prepareQuestImport(ctx, sourceDB, snapshotDB, target.Path, reportPath)
	if err != nil {
		return "", "", err
	}
	if report.OrphanCount() == 0 {
		reportPath = ""
	} else if err := writeReport(reportPath, report, true); err != nil {
		return "", "", err
	}
	if err := target.VerifyPath(); err != nil {
		return "", reportPath, err
	}
	store, err := quest.NewStore(target.Path)
	if err != nil {
		return "", reportPath, err
	}
	defer func() { err = errors.Join(err, store.Close()) }()
	replayed, err := store.ReplayMigration(ctx, cls.rows())
	if err != nil {
		return "", reportPath, err
	}
	if replayed {
		return "already_copied", reportPath, nil
	}
	return "copied", reportPath, nil
}
