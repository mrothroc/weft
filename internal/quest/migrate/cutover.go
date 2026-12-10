package migrate

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"time"
	"wefthq.dev/weft/internal/storepaths"

	"wefthq.dev/weft/internal/quest"

	_ "modernc.org/sqlite"
)

// Options configures a cutover run. Only SourceDBPath is required; the other
// paths default relative to the source / quest.db when empty.
type Options struct {
	// SourceDBPath is the legacy weft-local SDLC store (.weft/weft.db) to read
	// quest rows from. Required.
	SourceDBPath string
	// QuestDBPath is the destination core quest store (.weft/quest.db). Defaults
	// to <dir(source)>/quest.db.
	QuestDBPath string
	// BackupPath is where the source snapshot backup is written (via VACUUM
	// INTO). Must NOT already exist. Defaults to
	// <source>.cutover-backup-<timestamp>.
	BackupPath string
	// ReportPath is where the JSON orphan report is written. Defaults to
	// <dir(quest.db)>/quest-cutover-report.json.
	ReportPath string
}

// Cutover performs the one-shot quest data cutover and returns the report.
//
// Steps: back up the source (VACUUM INTO); read quest rows from the backup
// snapshot; classify valid vs FK-orphan rows against source maps with transitive
// propagation; write the orphan report; insert valid rows into an empty quest.db
// preserving ids/timestamps inside a deferred-FK transaction; assert
// foreign_key_check is empty and counts match. The source database is only read;
// it is never modified.
func Cutover(ctx context.Context, opts Options) (*Report, error) {
	if opts.SourceDBPath == "" {
		return nil, fmt.Errorf("cutover: SourceDBPath is required")
	}
	dir, err := storepaths.ProjectFamilyDir(opts.SourceDBPath)
	if err != nil {
		return nil, err
	}
	guard, err := storepaths.LockProjectStore(dir, false, true)
	if err != nil {
		return nil, err
	}
	defer func() { _ = guard.Close() }()
	if dir != "" && guard == nil {
		return nil, fmt.Errorf("cutover: project state directory %q does not exist", dir)
	}
	if err := guard.CheckPending(); err != nil {
		return nil, err
	}
	if err := requireFile(opts.SourceDBPath); err != nil {
		return nil, err
	}

	questDBPath := opts.QuestDBPath
	if questDBPath == "" {
		questDBPath = filepath.Join(filepath.Dir(opts.SourceDBPath), "quest.db")
	}
	backupPath := opts.BackupPath
	if backupPath == "" {
		ts := time.Now().UTC().Format("20060102T150405Z")
		backupPath = opts.SourceDBPath + ".cutover-backup-" + ts
	}
	reportPath := opts.ReportPath
	if reportPath == "" {
		reportPath = filepath.Join(filepath.Dir(questDBPath), "quest-cutover-report.json")
	}

	// Fail closed if any two of the four paths alias the same file. Overlap would
	// break invariants: source==quest.db would let NewStore's schema init mutate
	// the legacy store (the source must be read-only); report==backup would
	// clobber the SQLite backup with JSON; etc.
	if err := checkDistinctPaths(map[string]string{
		"source":   opts.SourceDBPath,
		"quest-db": questDBPath,
		"backup":   backupPath,
		"report":   reportPath,
	}); err != nil {
		return nil, err
	}

	protected := []string{opts.SourceDBPath, opts.SourceDBPath + "-wal", opts.SourceDBPath + "-shm"}
	questTarget, err := storepaths.RefuseProtectedDestination(questDBPath, protected, quest.QuestDestinationKind)
	if err != nil {
		return nil, err
	}
	defer func() { _ = questTarget.Close() }()
	backupTarget, err := storepaths.RefuseProtectedDestination(backupPath, protected, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = backupTarget.Close() }()
	reportTarget, err := storepaths.RefuseProtectedDestination(reportPath, protected, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = reportTarget.Close() }()
	questDBPath, backupPath, reportPath = questTarget.Path, backupTarget.Path, reportTarget.Path

	// Fail closed if the backup path already exists: never clobber a prior backup.
	if _, err := os.Stat(backupPath); err == nil {
		return nil, fmt.Errorf("cutover: backup path %q already exists", backupPath)
	} else if !os.IsNotExist(err) {
		return nil, fmt.Errorf("cutover: checking backup path %q: %w", backupPath, err)
	}

	// Step 1: back up the source first (VACUUM INTO is atomic and folds WAL into
	// a consistent snapshot).
	if err := vacuumInto(ctx, opts.SourceDBPath, backupPath); err != nil {
		return nil, err
	}

	report, cls, err := prepareQuestImport(ctx, opts.SourceDBPath, backupPath, questDBPath, reportPath)
	if err != nil {
		return nil, err
	}
	if err := writeReportAtomic(reportPath, report); err != nil {
		return nil, err
	}

	// Step 5: open the destination store and fail closed if it is non-empty.
	store, err := quest.NewStore(questDBPath)
	if err != nil {
		return nil, fmt.Errorf("cutover: opening quest.db: %w", err)
	}
	defer func() { _ = store.Close() }()

	if err := requireEmptyDestination(ctx, store); err != nil {
		return nil, err
	}

	// Step 6: insert valid rows verbatim in one deferred-FK transaction.
	if err := insertValid(ctx, store, cls); err != nil {
		return nil, err
	}

	// Step 7: verify integrity + counts.
	violations, err := store.ForeignKeyCheck(ctx)
	if err != nil {
		return nil, err
	}
	if len(violations) != 0 {
		return nil, fmt.Errorf("cutover: quest.db has %d foreign-key violations after insert: %+v", len(violations), violations)
	}
	if err := assertCounts(ctx, store, cls); err != nil {
		return nil, err
	}

	return report, nil
}

func prepareQuestImport(ctx context.Context, sourcePath, backupPath, questDBPath, reportPath string) (*Report, *classification, error) {
	src, err := readSource(ctx, backupPath)
	if err != nil {
		return nil, nil, err
	}
	cls := classify(src)
	report := &Report{
		SourceDB:    sourcePath,
		BackupDB:    backupPath,
		QuestDB:     questDBPath,
		ReportPath:  reportPath,
		GeneratedAt: time.Now().UTC(),
		Summary: []TableSummary{
			{Table: "quests", Source: len(src.quests), Valid: len(cls.validQuests), Orphan: countOrphans(cls.orphans, "quests")},
			{Table: "strands", Source: len(src.strands), Valid: len(cls.validStrands), Orphan: countOrphans(cls.orphans, "strands")},
			{Table: "quest_journal", Source: len(src.journal), Valid: len(cls.validJournal), Orphan: countOrphans(cls.orphans, "quest_journal")},
		},
		Orphans: cls.orphans,
	}
	return report, cls, nil
}

func (cls *classification) rows() quest.MigrationRows {
	rows := quest.MigrationRows{Journal: cls.validJournal}
	for _, id := range cls.validQuestOrder {
		rows.Quests = append(rows.Quests, cls.validQuests[id])
	}
	for _, id := range cls.validStrandOrder {
		rows.Strands = append(rows.Strands, cls.validStrands[id])
	}
	return rows
}

func insertValid(ctx context.Context, store *quest.Store, cls *classification) error {
	return store.MigrateInsert(ctx, func(tx *quest.MigrateTx) error {
		return tx.InsertMigrationRows(cls.rows())
	})
}

func assertCounts(ctx context.Context, store *quest.Store, cls *classification) error {
	gotQuests, err := store.CountQuests(ctx)
	if err != nil {
		return err
	}
	if gotQuests != len(cls.validQuests) {
		return fmt.Errorf("cutover: quest count mismatch: quest.db has %d, expected %d valid", gotQuests, len(cls.validQuests))
	}
	gotStrands, err := store.CountStrands(ctx)
	if err != nil {
		return err
	}
	if gotStrands != len(cls.validStrands) {
		return fmt.Errorf("cutover: strand count mismatch: quest.db has %d, expected %d valid", gotStrands, len(cls.validStrands))
	}
	gotJournal, err := store.CountJournal(ctx)
	if err != nil {
		return err
	}
	if gotJournal != len(cls.validJournal) {
		return fmt.Errorf("cutover: journal count mismatch: quest.db has %d, expected %d valid", gotJournal, len(cls.validJournal))
	}
	return nil
}

func requireEmptyDestination(ctx context.Context, store *quest.Store) error {
	for _, c := range []struct {
		name string
		fn   func(context.Context) (int, error)
	}{
		{"quests", store.CountQuests},
		{"strands", store.CountStrands},
		{"quest_journal", store.CountJournal},
	} {
		n, err := c.fn(ctx)
		if err != nil {
			return err
		}
		if n != 0 {
			return fmt.Errorf("cutover: destination quest.db is not empty (%s has %d rows); refusing to run a duplicate/mixed cutover", c.name, n)
		}
	}
	return nil
}

// vacuumInto runs `VACUUM INTO backupPath` against the source database using a
// normal (non-immutable) read/write-capable connection so un-checkpointed WAL is
// folded into the consistent snapshot. The source is not otherwise modified.
func vacuumInto(ctx context.Context, sourcePath, backupPath string) error {
	checked, err := storepaths.RefuseProtectedDestination(backupPath, []string{sourcePath, sourcePath + "-wal", sourcePath + "-shm"}, nil)
	if err != nil {
		return err
	}
	defer func() { _ = checked.Close() }()
	if !checked.Fresh() {
		return storepaths.ErrProtectedDestination
	}
	if err = checked.Root.MkdirAll(filepath.Dir(checked.Name), 0755); err != nil {
		return err
	}
	stage := filepath.Join(filepath.Dir(checked.Name), ".store-backup-"+rand.Text())
	if err = checked.Root.Mkdir(stage, 0700); err != nil {
		return err
	}
	defer func() { _ = checked.Root.Remove(stage) }()
	stageFile := filepath.Join(stage, "snapshot")
	defer func() { _ = checked.Root.Remove(stageFile) }()
	backupPath = filepath.Join(checked.Root.Name(), stageFile)

	db, err := sql.Open("sqlite", "file:"+(&url.URL{Path: sourcePath}).EscapedPath())
	if err != nil {
		return fmt.Errorf("cutover: opening source for backup: %w", err)
	}
	db.SetMaxOpenConns(1)
	defer func() { _ = db.Close() }()

	// VACUUM INTO requires the target not to exist; we already asserted that.
	if _, err := db.ExecContext(ctx, `VACUUM INTO ?`, backupPath); err != nil {
		return fmt.Errorf("cutover: VACUUM INTO %q: %w", backupPath, err)
	}
	if err = checked.VerifyPath(); err != nil {
		return err
	}
	if err = checked.Root.Link(stageFile, checked.Name); err != nil {
		return err
	}
	return nil
}

// checkDistinctPaths rejects any two of the named paths that resolve to the same
// file. It compares cleaned absolute paths, and additionally uses os.SameFile for
// paths that already exist on disk so symlink/hardlink aliases are also caught.
func checkDistinctPaths(paths map[string]string) error {
	type entry struct {
		name string
		abs  string
	}
	var entries []entry
	for name, p := range paths {
		abs, err := filepath.Abs(p)
		if err != nil {
			return fmt.Errorf("cutover: resolving %s path %q: %w", name, p, err)
		}
		entries = append(entries, entry{name: name, abs: filepath.Clean(abs)})
	}
	for i := 0; i < len(entries); i++ {
		for j := i + 1; j < len(entries); j++ {
			if entries[i].abs == entries[j].abs || sameExistingFile(entries[i].abs, entries[j].abs) {
				return fmt.Errorf("cutover: %s and %s paths must be distinct (both resolve to %q)",
					entries[i].name, entries[j].name, entries[i].abs)
			}
		}
	}
	return nil
}

// sameExistingFile reports whether a and b both exist and are the same file
// (following symlinks/hardlinks). It returns false when either does not exist.
func sameExistingFile(a, b string) bool {
	ai, err := os.Stat(a)
	if err != nil {
		return false
	}
	bi, err := os.Stat(b)
	if err != nil {
		return false
	}
	return os.SameFile(ai, bi)
}

func requireFile(path string) error {
	info, err := os.Stat(path)
	if err != nil {
		if os.IsNotExist(err) {
			return fmt.Errorf("cutover: source database %q does not exist", path)
		}
		return fmt.Errorf("cutover: checking source database %q: %w", path, err)
	}
	if info.IsDir() {
		return fmt.Errorf("cutover: source database %q is a directory", path)
	}
	return nil
}

func writeReportAtomic(reportPath string, report *Report) error {
	return writeReport(reportPath, report, false)
}

func writeReport(reportPath string, report *Report, durable bool) error {
	checked, err := storepaths.RefuseProtectedDestination(reportPath, nil, nil)
	if err != nil {
		return err
	}
	defer func() { _ = checked.Close() }()
	if durable && !checked.Fresh() {
		return storepaths.ErrProtectedDestination
	}
	if err = checked.Root.MkdirAll(filepath.Dir(checked.Name), 0755); err != nil {
		return err
	}
	data, err := json.MarshalIndent(report, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	temp := filepath.Join(filepath.Dir(checked.Name), ".quest-report-"+rand.Text()+".tmp")
	f, err := checked.Root.OpenFile(temp, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0600)
	if err != nil {
		return err
	}
	defer func() { _ = checked.Root.Remove(temp) }()
	_, err = f.Write(data)
	if err == nil && durable {
		err = f.Sync()
	}
	err = errors.Join(err, f.Close())
	if err != nil {
		return err
	}
	if err = checked.VerifyPath(); err != nil {
		return err
	}
	if !checked.Fresh() {
		return checked.Root.Rename(temp, checked.Name)
	}
	if err = checked.Root.Link(temp, checked.Name); err != nil {
		return err
	}
	if durable {
		dir, err := checked.Root.Open(filepath.Dir(checked.Name))
		if err != nil {
			return err
		}
		if err := errors.Join(dir.Sync(), dir.Close()); err != nil {
			return err
		}
	}
	return checked.Root.Remove(temp)
}

func countOrphans(orphans []Orphan, table string) int {
	n := 0
	for _, o := range orphans {
		if o.Table == table {
			n++
		}
	}
	return n
}
