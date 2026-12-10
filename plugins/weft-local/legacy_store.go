package weftlocal

import (
	"context"
	"errors"

	"wefthq.dev/weft/internal/daemon/maintenance"
	"wefthq.dev/weft/internal/storepaths"

	"wefthq.dev/weft/internal/quest/migrate"
	"wefthq.dev/weft/plugins/weft-local/internal/storeinit"
)

// LegacyStoreMigration serves the private local storage cutover.
func (p *Plugin) LegacyStoreMigration(ctx context.Context, req migrate.ProjectStoreRequest) (result migrate.ProjectStoreResult, err error) {
	result = migrate.NewProjectStoreResult(p.projectRoot, req.Operation == "plan")
	result.ArchiveOnly = req.Operation == "archive"
	if result.ArchiveOnly != (req.ConfirmPreview != "") {
		return result, &ProtocolError{Code: "INVALID_PARAMS", Message: "confirmation is required only for archive apply"}
	}
	lazy, ok := p.store.(*lazyStore)
	if !ok || p.projectRoot == "" {
		return result, &ProtocolError{Code: "FAILED_PRECONDITION", Message: "legacy store inspection requires a project-local weft-local store"}
	}
	switch req.Operation {
	case "inspect":
		if err := storeinit.CheckLegacyStore(ctx, lazy.dbPath, p.projectRoot); err != nil {
			return result, storeinit.LegacyStoreProtocolError(err)
		}
		return result, nil
	case "plan", "apply", "archive":
		selected, selectionErr := storepaths.NormalizeStorePath(lazy.dbPath)
		canonical, canonicalErr := storepaths.NormalizeStorePath(result.SDLCDB)
		if selectionErr != nil || canonicalErr != nil || selected != canonical {
			result.Refuse("invalid_store_selection", "Project-store migration requires the canonical project store selection.", "Unset WEFT_DB and run quest-migrate --project-store from the project.")
			return result, nil
		}
		if req.Operation == "plan" {
			return storeinit.RunLegacyCutover(ctx, p.projectRoot, true), nil
		}
		admitted, finish, admissionErr := maintenance.StartHost(ctx, p.projectRoot, "legacy-store-cutover", p.runtimeInputs)
		if admissionErr != nil {
			result.Refuse("maintenance_admission_refused", admissionErr.Error(), "Wait for the active maintenance intent to clear.")
			return result, nil
		}
		defer func() { err = errors.Join(err, finish()) }()
		if err := lazy.handle.WithUnopened(func() {
			if result.ArchiveOnly {
				result = storeinit.RunLegacyArchive(admitted, p.projectRoot, req.ConfirmPreview)
			} else {
				result = storeinit.RunLegacyCutover(admitted, p.projectRoot, false)
			}
		}); err != nil {
			result.Refuse("store_already_open", err.Error(), "Stop project processes and retry in a new invocation.")
		}
		return result, nil
	default:
		return result, &ProtocolError{Code: "INVALID_PARAMS", Message: "invalid legacy store migration operation"}
	}
}
