package storeinit

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"wefthq.dev/weft/core/plugin/transport"
	"wefthq.dev/weft/internal/sqliteguard"
	"wefthq.dev/weft/internal/storepaths"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
)

func (e *LegacyStoreRefusal) Unwrap() error { return e.Cause }

const LegacyMigrationCommand = "weft quest-migrate --project-store --dry-run"

// LegacyStoreRefusal leaves the canonical store unopened until the sibling's
// data is deliberately selected or cut over.
type LegacyStoreRefusal struct {
	Source, Canonical string
	Cause             error
}

func (e *LegacyStoreRefusal) Error() string {
	if errors.Is(e.Cause, storepaths.ErrProjectArchivePending) {
		return e.Cause.Error()
	}
	if e.Cause != nil {
		return fmt.Sprintf("cannot inspect legacy store %q beside %q: %v. %s %s", e.Source, e.Canonical, e.Cause, legacyOffline, legacyChoice)
	}
	return fmt.Sprintf("legacy store %q contains weft-local data beside %q. %s %s", e.Source, e.Canonical, legacyOffline, legacyChoice)
}

// LegacyStoreProtocolError preserves the recovery paths at the plugin boundary.
func LegacyStoreProtocolError(err error) *transport.ProtocolError {
	if timeout := ProjectStoreLockTimeoutProtocolError(err, "FAILED_PRECONDITION"); timeout != nil {
		return timeout
	}
	var refusal *LegacyStoreRefusal
	if !errors.As(err, &refusal) {
		return nil
	}
	kind := "legacy_store_migration_required"
	if refusal.Cause != nil {
		kind = "legacy_store_inspection_failed"
	}
	var owner *sqliteguard.MaintenanceError
	if errors.Is(refusal.Cause, storepaths.ErrProjectStoreBusy) {
		kind = "project_store_busy"
	}
	if errors.Is(refusal.Cause, storepaths.ErrProjectArchivePending) {
		kind = "legacy_archive_pending"
	}
	next := LegacyMigrationCommand
	if kind == "legacy_archive_pending" {
		next = legacyArchiveRecovery
	}
	if errors.As(refusal.Cause, &owner) {
		kind = owner.Reason
	}
	return &transport.ProtocolError{
		Code:    "FAILED_PRECONDITION",
		Message: refusal.Error(),
		Details: map[string]any{"error_kind": kind, "legacy_path": refusal.Source, "canonical_path": refusal.Canonical, "next_action": next},
	}
}

// ProjectStoreLockTimeoutProtocolError carries the admission timeout across
// the provider boundary using the caller's protocol code.
func ProjectStoreLockTimeoutProtocolError(err error, code string) *transport.ProtocolError {
	if !errors.Is(err, storepaths.ErrProjectStoreLockTimeout) {
		return nil
	}
	message := err.Error()
	details := map[string]any{
		"error_kind":  "project_store_lock_timeout",
		"next_action": "Retry after project-store maintenance finishes.",
	}
	var refusal *LegacyStoreRefusal
	if errors.As(err, &refusal) {
		message = refusal.Cause.Error()
		details["legacy_path"] = refusal.Source
		details["canonical_path"] = refusal.Canonical
	}
	return &transport.ProtocolError{Code: code, Message: message, Details: details}
}

// CheckLegacyStore checks pending recovery for either family and checks the legacy sibling before canonical access.
func CheckLegacyStore(ctx context.Context, selected, projectRoot string) error {
	dir, err := storepaths.ProjectFamilyDir(selected)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return &LegacyStoreRefusal{Source: filepath.Join(projectRoot, storepaths.DirName, storepaths.LegacyProjectDBFileName), Canonical: selected, Cause: err}
	}
	guard, err := storepaths.ProbeProjectStore(dir, false)
	if err != nil {
		return &LegacyStoreRefusal{Source: filepath.Join(dir, storepaths.LegacyProjectDBFileName), Canonical: selected, Cause: err}
	}
	defer func() { _ = guard.Close() }()
	return checkLegacyStore(ctx, selected, guard)
}

func checkLegacyStore(ctx context.Context, selected string, guard *storepaths.ProjectStoreGuard) error {
	if guard == nil {
		return nil
	}
	canonical := filepath.Join(guard.Root.Name(), storepaths.ProjectDBFileName)
	source := filepath.Join(guard.Root.Name(), storepaths.LegacyProjectDBFileName)
	if err := guard.CheckPending(); err != nil {
		return &LegacyStoreRefusal{Source: source, Canonical: canonical, Cause: err}
	}
	selectedPath, err := storepaths.NormalizeStorePath(selected)
	if err != nil {
		return &LegacyStoreRefusal{Source: source, Canonical: canonical, Cause: err}
	}
	if selectedPath != canonical {
		return nil
	}
	info, err := optionalRegular(guard.Root, storepaths.LegacyProjectDBFileName)
	if err == nil && (info == nil || info.Size() == 0) {
		layout := legacyCutover{root: guard.Root}
		siblings, siblingErr := layout.companions(storepaths.LegacyProjectDBFileName)
		if siblingErr == nil && siblings == ([3]os.FileInfo{}) {
			return nil
		}
		return &LegacyStoreRefusal{Source: source, Canonical: canonical, Cause: errors.Join(siblingErr, errors.New("legacy companions require offline recovery"))}
	}
	if err != nil {
		return &LegacyStoreRefusal{Source: source, Canonical: canonical, Cause: err}
	}
	state, err := sqlite.InspectLegacyStore(ctx, source, false)
	if err != nil || state.Populated {
		return &LegacyStoreRefusal{Source: source, Canonical: canonical, Cause: err}
	}
	return nil
}
