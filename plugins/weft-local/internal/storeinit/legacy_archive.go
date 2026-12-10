package storeinit

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"wefthq.dev/weft/internal/quest/migrate"
	"wefthq.dev/weft/internal/sqliteguard"
	"wefthq.dev/weft/internal/storepaths"
)

func (c *legacyCutover) planArchive(ctx context.Context, result *migrate.ProjectStoreResult, confirm string) {
	if result.ArchiveOnly {
		source, err := optionalRegular(c.root, storepaths.LegacyProjectDBFileName)
		siblings, siblingErr := c.companions(storepaths.LegacyProjectDBFileName)
		if err := errors.Join(err, siblingErr); err != nil {
			result.Refuse("invalid_store_layout", err.Error(), legacyChoice)
			return
		}
		if source == nil && siblings == ([3]os.FileInfo{}) {
			result.Status = "no_legacy_store"
			return
		}
	}
	comparison, err := c.compare(ctx, result)
	result.SourceVersion = comparison.legacyState.Version
	result.QuestStatus = comparison.legacyState.QuestStatus
	result.CanonicalVersion = comparison.canonicalState.Version
	if len(comparison.canonical) > 0 {
		result.CanonicalStatus = "occupied"
	} else {
		result.CanonicalStatus = "absent"
	}
	if err != nil {
		kind := "inspection_incomplete"
		var owner *sqliteguard.MaintenanceError
		if errors.As(err, &owner) {
			kind = "owner_fenced"
		}
		result.Refuse(kind, err.Error(), legacyChoice)
		return
	}
	if comparison.legacyState.Version == 0 {
		result.Status = "no_legacy_store"
		return
	}
	if !comparison.canonicalState.Populated {
		if result.DryRun && result.CanonicalStatus == "absent" {
			c.planCutoverPreview(result, comparison)
			return
		}
		kind := "canonical_not_populated"
		if result.DryRun {
			kind = "destination_occupied"
		}
		result.Refuse(kind, "Archive requires a readable, populated canonical store.", legacyChoice)
		return
	}
	id, err := c.previewID(comparison)
	if err != nil {
		refuseLegacyInspection(result, err)
		return
	}
	if result.DryRun {
		result.PreviewID = id
		result.Refuse("destination_occupied", "Cutover requires a vacant canonical destination.", legacyChoice)
		return
	}
	if id != confirm {
		result.Refuse("preview_mismatch", "The confirmation does not match the current project-store families.", legacyChoice)
		return
	}
	if err := c.archiveLegacyOnly(ctx, result, comparison); err != nil {
		result.Refuse("legacy_archive_incomplete", err.Error(), legacyArchiveRecovery)
		result.Status = "incomplete"
		return
	}
	result.CanonicalStatus = "preserved"
	result.Status = "archived"
}

func (c *legacyCutover) planCutoverPreview(result *migrate.ProjectStoreResult, comparison legacyComparison) {
	if !comparison.legacyState.Populated {
		result.Status = "no_legacy_store"
		return
	}
	for _, file := range comparison.legacy {
		if file.Name == storepaths.LegacyProjectDBFileName+"-journal" {
			result.Refuse("inspection_incomplete", "Legacy rollback journal requires offline recovery before cutover.", legacyOffline)
			return
		}
	}
	if !legacyLayoutSupported(result) {
		return
	}
	result.Status = "ready"
}

type pendingArchive struct {
	Recovery string                      `json:"recovery_dir"`
	Retired  string                      `json:"archive_dir"`
	Files    []migrate.StoreFileEvidence `json:"files"`
}

func (c *legacyCutover) archiveLegacyOnly(ctx context.Context, result *migrate.ProjectStoreResult, comparison legacyComparison) error {
	archive := ".legacy-archive-" + rand.Text()
	recovery, retired := filepath.Join(archive, "recovery"), filepath.Join(archive, "retired")
	if err := c.root.Mkdir(archive, 0700); err != nil {
		return err
	}
	result.RecoveryDir, result.ArchiveDir = filepath.Join(c.root.Name(), recovery), filepath.Join(c.root.Name(), retired)
	for _, dir := range []string{recovery, retired} {
		if err := c.root.Mkdir(dir, 0700); err != nil {
			return err
		}
	}
	for _, member := range comparison.legacy {
		destination := filepath.Join(recovery, member.Name)
		got, exists, err := c.captureMember(ctx, member.Name, destination, true)
		if err != nil || !exists || got != member {
			return errors.Join(err, fmt.Errorf("legacy member changed before recovery copy: %s", member.Name))
		}
		if err := c.verifyArchivedMember(ctx, destination, member); err != nil {
			return err
		}
	}
	for _, barrier := range []struct{ dir, stage string }{
		{recovery, "archive-recovery-dir"}, {retired, "archive-empty-retirement-dir"},
		{archive, "archive-container"}, {".", "archive-recovery-barrier"},
	} {
		if err := c.sync(barrier.dir, barrier.stage); err != nil {
			return err
		}
	}
	record := pendingArchive{Recovery: result.RecoveryDir, Retired: result.ArchiveDir, Files: comparison.legacy}
	if err := c.verifyComparison(ctx, comparison); err != nil {
		return err
	}
	if err := c.publishPending(archive, record, result); err != nil {
		return err
	}
	if err := c.verifyComparison(ctx, comparison); err != nil {
		return err
	}
	for _, member := range comparison.legacy {
		if err := c.verifyRoot(); err != nil {
			return err
		}
		destination := filepath.Join(retired, member.Name)
		if _, err := c.root.Lstat(destination); !errors.Is(err, os.ErrNotExist) {
			return errors.Join(err, fmt.Errorf("archive destination is not vacant: %q", destination))
		}
		got, exists, err := c.captureMember(ctx, member.Name, "", false)
		if err != nil || !exists || got != member {
			return errors.Join(err, fmt.Errorf("legacy member changed before retirement: %s", member.Name))
		}
		if err := c.root.Rename(member.Name, destination); err != nil {
			return err
		}
		if err := c.verifyArchivedMember(ctx, destination, member); err != nil {
			return err
		}
	}
	if err := c.verifyComparison(ctx, legacyComparison{canonical: comparison.canonical}); err != nil {
		return err
	}
	if err := errors.Join(c.sync(retired, "archive-retired"), c.sync(".", "archive-retired-parent")); err != nil {
		return err
	}
	if err := c.root.Remove(storepaths.PendingProjectArchive); err != nil {
		return err
	}
	if err := c.sync(".", "archive-complete"); err != nil {
		// Retirement is durable. Restore the recovery fence if possible before
		// reporting uncertainty about removal of the pending record.
		return errors.Join(err, c.publishPending(archive, record, result))
	}
	result.PendingPath = ""
	return nil
}

func (c *legacyCutover) verifyArchivedMember(ctx context.Context, path string, want migrate.StoreFileEvidence) error {
	got, exists, err := c.captureMember(ctx, path, "", false)
	if err != nil || !exists || got.Size != want.Size || got.SHA256 != want.SHA256 {
		return errors.Join(err, fmt.Errorf("archive verification failed for %q", path))
	}
	return nil
}

func (c *legacyCutover) publishPending(archive string, record pendingArchive, result *migrate.ProjectStoreResult) error {
	staged := filepath.Join(archive, "pending-"+rand.Text())
	file, err := c.root.OpenFile(staged, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	defer func() { _ = c.root.Remove(staged) }()
	if err := errors.Join(json.NewEncoder(file).Encode(record), c.syncHandle("archive-pending-file", file), file.Close()); err != nil {
		return err
	}
	if err := c.root.Link(staged, storepaths.PendingProjectArchive); err != nil {
		return err
	}
	result.PendingPath = filepath.Join(c.root.Name(), storepaths.PendingProjectArchive)
	return c.sync(".", "archive-pending-barrier")
}
