package storeinit

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	coreplugin "wefthq.dev/weft/core/plugin"
	"wefthq.dev/weft/internal/quest/migrate"
	"wefthq.dev/weft/internal/sqliteguard"
	"wefthq.dev/weft/internal/storepaths"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
)

var legacyCompanions = []string{"-wal", "-shm", "-journal"}

const legacyOffline = "Stop every process that can open the project stores, then retry from the project."
const legacyArchiveRecovery = "Keep the reported recovery artifacts. Follow the partial archival recovery in docs/migrate-and-escape.md."

type legacyCutover struct {
	root       *os.Root
	identity   os.FileInfo
	guard      *storepaths.ProjectStoreGuard
	source     os.FileInfo
	siblings   [3]os.FileInfo
	syncHandle func(string, *os.File) error
}

// RunLegacyCutover admits and executes the project-local file cutover.
func RunLegacyCutover(ctx context.Context, projectRoot string, dryRun bool) migrate.ProjectStoreResult {
	result := migrate.NewProjectStoreResult(projectRoot, dryRun)
	runLegacyCutover(ctx, &result, func(_ string, dir *os.File) error { return dir.Sync() })
	return result
}

func runLegacyCutover(ctx context.Context, result *migrate.ProjectStoreResult, syncHandle func(string, *os.File) error) {
	runLegacyProjectMigration(ctx, result, "", syncHandle)
}

// RunLegacyArchive retires only the legacy family after matching a preview.
func RunLegacyArchive(ctx context.Context, projectRoot, confirm string) migrate.ProjectStoreResult {
	result := migrate.NewProjectStoreResult(projectRoot, false)
	result.ArchiveOnly = true
	runLegacyProjectMigration(ctx, &result, confirm, func(_ string, dir *os.File) error { return dir.Sync() })
	return result
}

func runLegacyProjectMigration(ctx context.Context, result *migrate.ProjectStoreResult, confirm string, syncHandle func(string, *os.File) error) {
	stateDir, err := storepaths.ProjectFamilyDir(result.SourceDB)
	if err != nil || stateDir == "" {
		result.Refuse("invalid_store_layout", fmt.Sprintf("cannot resolve project state directory for %q: %v", result.SourceDB, err), legacyOffline)
		return
	}
	var guard *storepaths.ProjectStoreGuard
	if result.DryRun {
		guard, err = storepaths.ProbeProjectStore(stateDir, true)
	} else {
		guard, err = storepaths.LockProjectStore(stateDir, false, true)
	}
	if err != nil {
		switch {
		case errors.Is(err, storepaths.ErrProjectStoreBusy):
			result.Refuse("project_store_busy", err.Error(), legacyOffline)
		case errors.Is(err, storepaths.ErrProjectStoreLockIO) && result.DryRun:
			result.Refuse("inspection_incomplete", err.Error(), "Check access to the project state directory and lock, then retry.")
		case errors.Is(err, storepaths.ErrProjectStoreLockIO):
			result.Refuse("migration_backup_failed", err.Error(), "Check space and write access beside the store, then retry.")
			result.Status = "failed"
		default:
			result.Refuse("invalid_store_layout", err.Error(), legacyOffline)
		}
		return
	}
	if guard == nil {
		if result.DryRun {
			result.Status = "no_legacy_store"
		} else {
			result.Refuse("invalid_store_layout", "Project state directory is absent.", legacyOffline)
		}
		return
	}
	defer func() { _ = guard.Close() }()
	if err := guard.CheckPending(); err != nil {
		result.PendingPath = filepath.Join(guard.Root.Name(), storepaths.PendingProjectArchive)
		result.Refuse("legacy_archive_pending", err.Error(), legacyArchiveRecovery)
		return
	}
	cutover := legacyCutover{root: guard.Root, guard: guard, syncHandle: syncHandle}
	if result.DryRun || result.ArchiveOnly {
		cutover.planArchive(ctx, result, confirm)
		return
	}
	if !cutover.plan(ctx, result) {
		return
	}
	cutover.apply(ctx, result)
}

func (c *legacyCutover) plan(ctx context.Context, result *migrate.ProjectStoreResult) bool {
	source, err := optionalRegular(c.root, storepaths.LegacyProjectDBFileName)
	if err != nil {
		result.Refuse("invalid_store_layout", err.Error(), legacyOffline)
		return false
	}
	siblings, err := c.companions(storepaths.LegacyProjectDBFileName)
	if err != nil {
		result.Refuse("invalid_store_layout", err.Error(), legacyOffline)
		return false
	}
	if source == nil || source.Size() == 0 {
		if siblings != ([3]os.FileInfo{}) {
			result.Refuse("legacy_cleanup_required", "Legacy database companions need offline recovery.", legacyArchiveRecovery)
			return false
		}
		result.Status = "no_legacy_store"
		return false
	}
	if siblings[2] != nil {
		result.Refuse("inspection_incomplete", "Legacy rollback journal requires offline recovery.", legacyOffline)
		return false
	}
	if err := c.canonicalAbsent(); err != nil {
		result.CanonicalStatus = "occupied"
		result.Refuse("destination_occupied", err.Error(), legacyChoice)
		return false
	}
	observed, err := sqlite.InspectLegacyStore(ctx, result.SourceDB, false)
	if err == nil {
		err = c.verifyFamily(source, siblings)
	}
	if err != nil {
		refuseLegacyInspection(result, err)
		return false
	}
	if !observed.Populated {
		result.Status = "no_legacy_store"
		return false
	}
	result.SourceVersion = observed.Version
	result.QuestStatus = observed.QuestStatus
	if !legacyLayoutSupported(result) {
		return false
	}
	result.CanonicalStatus = "absent"
	result.Status = "ready"
	c.source, c.siblings = source, siblings
	return true
}

func legacyLayoutSupported(result *migrate.ProjectStoreResult) bool {
	if !sqlite.LegacyVersionSupported(result.SourceVersion) {
		result.Refuse("unsupported_legacy_schema", fmt.Sprintf("Cannot upgrade the legacy schema at version %d.", result.SourceVersion), "Use a compatible weft-local binary to export the legacy data.")
		return false
	}
	if result.QuestStatus == "incomplete" {
		result.Refuse("incomplete_quest_layout", "Legacy quest tables are incomplete.", "Recover the missing quest tables before retrying.")
		return false
	}
	return true
}

func (c *legacyCutover) apply(ctx context.Context, result *migrate.ProjectStoreResult) {
	linked := false
	err := sqlite.WithLegacyStoreReservation(ctx, result.SourceDB, func(current sqlite.LegacyStoreState) error {
		if current.Version != result.SourceVersion || current.QuestStatus != result.QuestStatus {
			return errors.New("legacy store changed before the reservation")
		}
		return c.verifyFamily(c.source, c.siblings)
	}, func() error {
		if err := c.canonicalAbsent(); err != nil {
			return err
		}
		var err error
		result.BackupDB, err = sqliteguard.BackupBeforeMigration(ctx, result.SourceDB, result.SourceVersion)
		if err != nil {
			return err
		}
		if progress := coreplugin.ProgressFromContext(ctx); progress != nil {
			progress(fmt.Sprintf("weft-local backed up %q to %q", result.SourceDB, result.BackupDB))
		}
		if result.QuestStatus == "pending" {
			result.QuestStatus, result.ReportPath, err = migrate.CutoverFromSnapshot(ctx, result.SourceDB, result.BackupDB, result.QuestDB)
			if err != nil {
				return err
			}
		}
		linked, result.StagingDir, err = c.publish(ctx, result.BackupDB)
		return err
	})
	if err != nil {
		var backupErr *sqliteguard.MigrationBackupError
		switch {
		case linked:
			result.CanonicalStatus = "present_unverified"
			result.Refuse("publish_durability_uncertain", fmt.Sprintf("The canonical link was created but publication durability is uncertain: %v", err), legacyArchiveRecovery)
			result.Status = "incomplete"
		case errors.As(err, &backupErr):
			result.Refuse("migration_backup_failed", backupErr.Error(), "Check space and write access beside the store, then retry.")
			result.Status = "failed"
		case errors.Is(err, errLegacyStageCleanup):
			result.Refuse("staging_cleanup_failed", err.Error(), legacyArchiveRecovery)
			result.Status = "failed"
		case errors.Is(err, errLegacyDestinationOccupied):
			result.Refuse("destination_occupied", err.Error(), legacyChoice)
		case errors.Is(err, migrate.ErrQuestReplayConflict):
			result.Refuse("quest_destination_conflict", err.Error(), "Preserve the existing quest store and resolve the differing data before retrying.")
		case result.BackupDB != "":
			result.Refuse("project_store_migration_failed", err.Error(), "Keep the durable backup and resolve the reported failure before retrying.")
			result.Status = "failed"
		default:
			refuseLegacyInspection(result, err)
		}
		return
	}

	result.CanonicalStatus = "published"
	result.ArchiveDir, err = c.archive()
	if err != nil {
		result.Refuse("legacy_archive_incomplete", fmt.Sprintf("The canonical copy was published. Legacy archival may be incomplete: %v", err), legacyArchiveRecovery)
		result.Status = "incomplete"
		return
	}
	result.Status = "migrated"
}

func refuseLegacyInspection(result *migrate.ProjectStoreResult, err error) {
	var owner *sqliteguard.MaintenanceError
	switch {
	case errors.As(err, &owner):
		result.Refuse("owner_fenced", owner.Error(), legacyOffline)
	case sqliteguard.IsContention(err):
		result.Refuse("source_busy", err.Error(), legacyOffline)
	default:
		result.Refuse("legacy_store_inspection_failed", err.Error(), legacyOffline)
	}
}
